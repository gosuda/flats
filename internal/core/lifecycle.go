package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"time"

	"github.com/gosuda/flats/internal/bundle"
	"github.com/gosuda/flats/internal/contenttype"
	"github.com/gosuda/flats/internal/slug"
	"github.com/gosuda/flats/internal/store"
)

const (
	dataUntouched = "The health check did not run. Live data was not changed."
	dataIsolated  = "The health check ran on a copy of the data. Live data was not changed."
)

// PendingApproval is returned when an action was recorded and not applied.
type PendingApproval struct {
	ActionResult
}

func (e *PendingApproval) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return ErrPending.Error()
}

func (e *PendingApproval) Unwrap() error { return ErrPending }

// Each approval that freezes the visibility of a flat also freezes its
// sign-in sequence in SignInSeq, so that it never applies under a notice that
// knew another sign-in setting (docs/spec/portal-sign-in.md, rule 23). A
// request stored before sign-in has none and is not checked.
type publishParams struct {
	Revision     int    `json:"revision"`
	Hash         string `json:"hash"`
	BaseVersion  int    `json:"base_version"`
	ExpectedLive int    `json:"expected_live"`
	Visibility   string `json:"visibility"`
	Providers    string `json:"providers"`
	SignInSeq    *int64 `json:"signin_seq,omitempty"`
}

type activateParams struct {
	Version      int    `json:"version"`
	Hash         string `json:"hash"`
	ExpectedLive int    `json:"expected_live"`
	Visibility   string `json:"visibility"`
	Providers    string `json:"providers"`
	SignInSeq    *int64 `json:"signin_seq,omitempty"`
}

type rollbackParams struct {
	Hash         string `json:"hash"`
	Snapshot     string `json:"snapshot,omitempty"`
	SnapshotHash string `json:"snapshot_hash,omitempty"`
	Version      int    `json:"version"`
	ExpectedLive int    `json:"expected_live"`
	RestoreData  bool   `json:"restore_data"`
	Visibility   string `json:"visibility"`
	Providers    string `json:"providers"`
	SignInSeq    *int64 `json:"signin_seq,omitempty"`
}

// visibilityParams is the frozen state of a set_visibility request. A
// Version-model flat (website, page) also freezes its live version: the
// approval covers that version. A Revision-model flat (document, design)
// freezes the flat's ID instead: the approval covers that flat, not one
// revision, so content changes while it is pending do not make it stale,
// approving it exposes the content as it is when the change applies, and it
// never applies to another flat created later under the same slug.
// Requests stored before flat IDs froze the live version of every flat and
// keep that rule.
//
// Access is the requested public access level (view or edit, empty for
// Private) and FromAccess the level when requested. AccessSeq freezes the
// flat's access_seq: any visibility or level change since then makes the
// request stale, even a round trip back to the same pair. A request stored
// before public access levels has no AccessSeq and applies only as view.
type visibilityParams struct {
	Visibility   string `json:"visibility"`
	From         string `json:"from"`
	ExpectedLive *int   `json:"expected_live,omitempty"`
	Providers    string `json:"providers"`
	FlatID       string `json:"flat_id,omitempty"`
	Access       string `json:"access,omitempty"`
	FromAccess   string `json:"from_access,omitempty"`
	AccessSeq    *int64 `json:"access_seq,omitempty"`
	SignInSeq    *int64 `json:"signin_seq,omitempty"`
}

func (s *Service) contentDir(slugName string, v store.Version) string {
	if !v.Published && v.Revision > 0 {
		return s.draftRevDir(slugName, v.Revision)
	}
	return s.versionDir(slugName, v.Number)
}

func (s *Service) draftRevDir(slugName string, revision int) string {
	return filepath.Join(s.flatDir(slugName), "draft-revs", strconv.Itoa(revision))
}

func (s *Service) lifecycleNet() (LifecycleNet, bool) {
	if s.cfg.Lifecycle != nil {
		return s.cfg.Lifecycle, true
	}
	return nil, false
}

// providerKeyWhat names what a changed providerKey means in a stale
// approval: the flat's provider permissions, or the host's network
// configuration that ExposurePolicy covers (such as the reverse proxy
// template and kind, or the zrok and NetBird accounts).
const providerKeyWhat = "provider permissions or network configuration"

func (s *Service) providerKey(ctx context.Context, slugName string) (string, error) {
	ps, err := s.st.PermittedProviders(ctx, slugName)
	if err != nil {
		return "", err
	}
	slices.Sort(ps)
	key := strings.Join(ps, ",")
	if observer, ok := s.cfg.Lifecycle.(LifecycleObserver); ok {
		policy, err := observer.ExposurePolicy(ctx)
		if err != nil {
			return "", err
		}
		key += "\n" + policy
	}
	return key, nil
}

func (s *Service) permittedIDs(ctx context.Context, slugName string) ([]ProviderID, error) {
	ps, err := s.st.PermittedProviders(ctx, slugName)
	if err != nil {
		return nil, err
	}
	out := make([]ProviderID, 0, len(ps))
	for _, p := range ps {
		out = append(out, ProviderID(p))
	}
	return out, nil
}

// frozenKey is the idempotency key of a request: identical pending requests
// share it.
func frozenKey(slugName, action string, params any) (string, []byte, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256([]byte(slugName + "\n" + action + "\n" + string(raw)))
	return hex.EncodeToString(sum[:]), raw, nil
}

func (s *Service) requestFrozen(ctx context.Context, slugName, action string, params any, via Via, reason string) (ActionResult, error) {
	key, raw, err := frozenKey(slugName, action, params)
	if err != nil {
		return ActionResult{}, err
	}
	if existing, err := s.st.FindOpenApprovalByKey(ctx, key); err == nil {
		url := s.ApprovalURL(ctx, existing.ID)
		return ActionResult{Status: "pending_approval", Approval: &existing, ApprovalURL: url,
			Message: "This action is already waiting for the operator. Nothing changes until they approve it in the web console."}, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return ActionResult{}, err
	}
	tokenID, by := requester(ctx)
	a := store.Approval{
		ID: "apr-" + slug.Random(12), Flat: slugName, Action: action, Params: raw,
		Status: "pending", Via: string(via), Reason: reason, RequestedAt: s.now(), IdempotencyKey: key,
		RequestedTokenID: tokenID, RequestedBy: by,
	}
	if err := s.st.InsertApproval(ctx, a); err != nil {
		if existing, ferr := s.st.FindOpenApprovalByKey(ctx, key); ferr == nil {
			url := s.ApprovalURL(ctx, existing.ID)
			return ActionResult{Status: "pending_approval", Approval: &existing, ApprovalURL: url,
				Message: "This action is already waiting for the operator. Nothing changes until they approve it in the web console."}, nil
		}
		return ActionResult{}, err
	}
	url := s.ApprovalURL(ctx, a.ID)
	// The frozen state of some requests holds what a log line must not show (the entries of a sign-in allowlist);
	// such params give the event its own form.
	data := params
	if p, ok := params.(interface{ eventData() any }); ok {
		data = p.eventData()
	}
	s.Event(ctx, slugName, "warn", "approval", fmt.Sprintf("%s requested via %s; waiting for the operator: %s", action, surface(ctx, via), url), data)
	if s.notifying() {
		// The row carries the ID of the flat, which the insert looked up.
		if row, err := s.st.GetApproval(ctx, a.ID); err == nil {
			s.notifyApproval(ctx, eventApprovalCreated, "pending", row)
		}
	}
	return ActionResult{Status: "pending_approval", Approval: &a, ApprovalURL: url,
		Message: "This action needs the operator's approval. Share the approval link with them; nothing changes until they approve it in the web console."}, nil
}

func pending(res ActionResult) (DeployResult, error) {
	return DeployResult{}, &PendingApproval{ActionResult: res}
}

func (s *Service) latestVersion(ctx context.Context, slugName string) (store.Version, bool, error) {
	vs, err := s.st.ListVersions(ctx, slugName)
	if err != nil {
		return store.Version{}, false, err
	}
	if len(vs) == 0 {
		return store.Version{}, false, nil
	}
	return vs[0], true, nil
}

func (s *Service) requestDeploy(ctx context.Context, slugName string, n int, via Via) (DeployResult, error) {
	unlock := s.lock(slugName)
	defer unlock()
	f, err := s.st.GetFlat(ctx, slugName)
	if err != nil {
		return DeployResult{}, err
	}
	if err := s.refuseUnversioned(ctx, f); err != nil {
		return DeployResult{}, err
	}
	if n <= 0 {
		return DeployResult{}, invalidf("version must be a positive integer; save the draft as a new version first, then deploy that version")
	}
	providers, err := s.providerKey(ctx, slugName)
	if err != nil {
		return DeployResult{}, err
	}
	v, err := s.st.GetVersion(ctx, slugName, n)
	if err != nil {
		return DeployResult{}, err
	}
	if err := s.checkCandidateType(ctx, f, v.Manifest, fmt.Sprintf("version %d", n)); err != nil {
		return DeployResult{}, err
	}
	res, err := s.requestFrozen(ctx, slugName, "activate", activateParams{
		Version: n, Hash: v.Hash, ExpectedLive: f.LiveVersion,
		Visibility: string(f.Visibility.Canonical()), Providers: providers, SignInSeq: &f.SignInSeq,
	}, via, "")
	if err != nil {
		return DeployResult{}, err
	}
	return pending(res)
}

func (s *Service) requestRollback(ctx context.Context, slugName string, to int, restoreData bool, via Via) (DeployResult, error) {
	unlock := s.lock(slugName)
	defer unlock()
	f, err := s.st.GetFlat(ctx, slugName)
	if err != nil {
		return DeployResult{}, err
	}
	if err := s.refuseUnversioned(ctx, f); err != nil {
		return DeployResult{}, err
	}
	if f.LiveVersion == 0 {
		return DeployResult{}, ErrNotDeployed
	}
	if to == 0 {
		if to, err = s.previousLive(ctx, f); err != nil {
			return DeployResult{}, err
		}
	}
	if to == f.LiveVersion {
		return DeployResult{}, fmt.Errorf("%w: version %d is already live", ErrConflict, to)
	}
	v, err := s.st.GetVersion(ctx, slugName, to)
	if err != nil {
		return DeployResult{}, err
	}
	if err := s.checkCandidateType(ctx, f, v.Manifest, fmt.Sprintf("version %d", to)); err != nil {
		return DeployResult{}, err
	}
	providers, err := s.providerKey(ctx, slugName)
	if err != nil {
		return DeployResult{}, err
	}
	snapshot, shash := "", ""
	if restoreData {
		snapshot, err = s.liveSnapshot(slugName, f.LiveVersion)
		if err != nil {
			return DeployResult{}, err
		}
		shash, err = snapshotHash(filepath.Join(s.snapshotDir(slugName), snapshot))
		if err != nil {
			return DeployResult{}, err
		}
	}
	res, err := s.requestFrozen(ctx, slugName, "rollback", rollbackParams{
		Version: to, ExpectedLive: f.LiveVersion, RestoreData: restoreData, Hash: v.Hash, Snapshot: snapshot, SnapshotHash: shash,
		Visibility: string(f.Visibility.Canonical()), Providers: providers, SignInSeq: &f.SignInSeq,
	}, via, "")
	if err != nil {
		return DeployResult{}, err
	}
	return pending(res)
}

func (s *Service) requestVisibility(ctx context.Context, slugName string, vis store.Visibility, access string, via Via, reason string) (ActionResult, error) {
	if !vis.Valid() {
		return ActionResult{}, invalidf("unknown visibility %q (use private or public)", vis)
	}
	vis = vis.Canonical()
	switch {
	case vis == store.Private && access != "":
		return ActionResult{}, invalidf("a private flat has no public access level; omit access")
	case vis.Public() && access == "":
		access = store.AccessView
	case vis.Public() && access != store.AccessView && access != store.AccessEdit:
		return ActionResult{}, invalidf("unknown public access %q (use view or edit)", access)
	}
	// The state read here and the recorded request belong to one flat: a
	// delete, rename or save cannot finish in between.
	unlock, err := s.lockCtx(ctx, slugName)
	if err != nil {
		return ActionResult{}, err
	}
	defer unlock()
	f, err := s.st.GetFlat(ctx, slugName)
	if err != nil {
		return ActionResult{}, err
	}
	t, err := s.flatType(ctx, f)
	if err != nil {
		return ActionResult{}, err
	}
	if access == store.AccessEdit && !publicEditType(t) {
		return ActionResult{}, invalidf("only a board or a document can be edited by anyone; use access view")
	}
	if f.Visibility.Canonical() == vis && f.PublicAccess == access {
		res := ActionResult{Status: "done", Message: "visibility unchanged"}
		if note := s.repairLevelLocked(ctx, f); note != "" {
			res.Message += "; " + note
		}
		fv := s.view(ctx, f)
		res.Flat, res.Notice = &fv, fv.PublicNotice
		return res, nil
	}
	if vis.Public() {
		if f.LiveVersion == 0 {
			return ActionResult{}, fmt.Errorf("%w: publish and deploy a version before making this flat public", ErrConflict)
		}
		if !f.Visibility.Public() {
			if err := s.refuseSignInPublic(ctx, f); err != nil {
				return ActionResult{}, err
			}
		}
	}
	providers, err := s.providerKey(ctx, slugName)
	if err != nil {
		return ActionResult{}, err
	}
	live := f.LiveVersion
	legacy := visibilityParams{Visibility: string(vis), From: string(f.Visibility.Canonical()), ExpectedLive: &live, Providers: providers}
	seq := f.AccessSeq
	p := legacy
	p.Access, p.FromAccess, p.AccessSeq, p.SignInSeq = access, f.PublicAccess, &seq, &f.SignInSeq
	if contenttype.RevisionModel(t) && f.ID != "" {
		p.ExpectedLive, p.FlatID = nil, f.ID
	}
	if contenttype.RevisionModel(t) && f.ID != "" && access != store.AccessEdit {
		// A request stored before flat IDs is the same request while the
		// live version it froze still runs; reuse it rather than adding a
		// second pending approval for one change. A rename moves approvals
		// to the new slug but keeps their keys, so a key of this slug can
		// belong to a renamed flat's approval: reuse only one of this slug.
		// It applies only as view, so a request for edit never reuses it.
		if key, _, err := frozenKey(slugName, "set_visibility", legacy); err != nil {
			return ActionResult{}, err
		} else if existing, err := s.st.FindOpenApprovalByKey(ctx, key); err == nil && existing.Flat == slugName {
			res := ActionResult{Status: "pending_approval", Approval: &existing, ApprovalURL: s.ApprovalURL(ctx, existing.ID),
				Message: "This action is already waiting for the operator. Nothing changes until they approve it in the web console."}
			res.Notice = pendingVisibilityNotice(vis, access, t, f.SignInProvider != "")
			return res, nil
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return ActionResult{}, err
		}
	}
	res, err := s.requestFrozen(ctx, slugName, "set_visibility", p, via, reason)
	if err != nil {
		return ActionResult{}, err
	}
	res.Notice = pendingVisibilityNotice(vis, access, t, f.SignInProvider != "")
	return res, nil
}

// pendingVisibilityNotice is the notice of a pending visibility request
// for a flat of type t, which has sign-in on when signIn is true.
func pendingVisibilityNotice(vis store.Visibility, access, t string, signIn bool) string {
	switch {
	case access == store.AccessEdit:
		return PendingPublicNotice(t, store.AccessEdit, signIn)
	case vis.Public():
		return PendingPublicNotice(t, store.AccessView, signIn)
	}
	return ""
}

func (s *Service) publicAvailable(ctx context.Context, slugName string) error {
	portal, err := s.st.ProviderPermitted(ctx, slugName, store.ProviderPortal)
	if err != nil {
		return err
	}
	funnel, err := s.st.ProviderPermitted(ctx, slugName, store.ProviderFunnel)
	if err != nil {
		return err
	}
	other := false
	for _, id := range []string{store.ProviderZrok, store.ProviderCFQuick, store.ProviderNetbirdExpose, store.ProviderProxyPublic} {
		permitted, err := s.st.ProviderPermitted(ctx, slugName, id)
		if err != nil {
			return err
		}
		other = other || permitted
	}
	if _, ok := s.lifecycleNet(); ok && (portal || funnel || other) {
		return nil
	}
	if portal && s.cfg.Public != nil {
		return nil
	}
	if portal && s.cfg.Public == nil {
		return errPublicDisabled()
	}
	return fmt.Errorf("%w: %w: permit tailscale-funnel, portal, zrok, cloudflare-quick, netbird-expose or proxy-public before making this flat public", ErrConflict, ErrProviderNotPermitted)
}

// SetProviderPermission records an explicit non-local provider permission.
// Only the console may call it. It does not publish the flat or change visibility.
//
// A revocation stops the provider's routes before the permission is removed.
// A grant is committed first, then applied to the live runtime when visibility
// permits that provider (see applyProviderGrant), without a deploy or
// restart. If that route fails to open, the grant stays recorded (a repeated
// grant, the next deploy or restart retries it), an
// exposure error event is logged and the returned error wraps
// ErrProviderNotReady.
func (s *Service) SetProviderPermission(ctx context.Context, slugName, provider string, permitted bool, via Via) error {
	unlock := s.lock(slugName)
	defer unlock()
	if via != ViaConsole {
		return forbiddenf("only the operator can permit a network provider")
	}
	switch provider {
	case store.ProviderTailscale, store.ProviderFunnel, store.ProviderPortal, store.ProviderZrok, store.ProviderCFQuick, store.ProviderNetbird, store.ProviderNetbirdExpose,
		store.ProviderProxy, store.ProviderProxyPublic:
	case store.ProviderLocal:
		return invalidf("local is always permitted")
	default:
		return invalidf("unknown provider %q", provider)
	}
	f, err := s.st.GetFlat(ctx, slugName)
	if err != nil {
		return err
	}
	if !permitted {
		if err := s.revokeProviderRoutes(ctx, slugName, ProviderID(provider)); err != nil {
			return err
		}
	}
	// The store refuses a grant that sign-in excludes in the transaction that would write it.
	changed, err := s.st.SetProviderPermission(ctx, slugName, provider, permitted, s.audit(ctx, via))
	if err != nil {
		return signInConflict(slugName, err)
	}
	if changed {
		s.notifyProvider(ctx, f, provider, permitted)
	}
	s.Event(ctx, slugName, "info", "provider", fmt.Sprintf("provider %s permitted=%t via %s", provider, permitted, surface(ctx, via)), nil)
	if !permitted {
		return nil
	}
	if err := s.applyProviderGrant(ctx, f, ProviderID(provider)); err != nil {
		if ae, ok := err.(*PortalAuthError); ok && ae.StopErr == nil {
			// portal.require_auth refuses the route (docs/spec/portal-require-auth.md, rule 20): the grant is recorded,
			// and allowing it again, a deploy or a restart does not help.
			s.Event(ctx, slugName, "warn", "exposure", fmt.Sprintf("provider %s permitted, but its route is refused: %s", provider, ae.Detail), nil)
			return fmt.Errorf("%w: %s is permitted, but its route is refused: %s", ErrProviderNotReady, provider, ae.Detail)
		}
		s.Event(ctx, slugName, "error", "exposure", fmt.Sprintf("provider %s permitted, but its route did not open: %v", provider, err), nil)
		return fmt.Errorf("%w: %s is permitted, but its route did not open (allow this provider again, deploy or restart to retry): %v", ErrProviderNotReady, provider, err)
	}
	return nil
}

// applyProviderGrant opens the explicitly granted current route on a live flat:
// private route providers may serve either visibility; public providers may
// serve only an already Public flat. The legacy backend needs no re-run.
// Only the granted endpoint decides success; a sibling route's error is logged,
// not returned. Rename aliases keep their routes until the next restart.
func (s *Service) applyProviderGrant(ctx context.Context, f store.Flat, provider ProviderID) error {
	publicGrant := PublicProvider(provider) && f.Visibility.Public()
	if !PrivateRouteProvider(provider) && !publicGrant {
		return nil
	}
	return s.reapplyExposure(ctx, f, provider, publicGrant)
}

// RetryProviderRoutes opens again, as a grant does, the routes of every
// running flat that allows mesh (or, for a Public flat that does not, the
// approved public routes of provider public), for a key registered while the
// host runs: routes that failed for want of it open now. A public route is
// only retried when the flat's approved exposure already used it, so this
// never publishes anything new. Failures are recorded as flat events.
func (s *Service) RetryProviderRoutes(ctx context.Context, mesh, public ProviderID) {
	flats, err := s.st.ListFlats(ctx)
	if err != nil {
		return
	}
	for _, f := range flats {
		permitted, err := s.permittedIDs(ctx, f.Slug)
		if err != nil {
			continue
		}
		// While sign-in is on, a key change opens no public route but Portal (docs/spec/portal-sign-in.md, rule
		// 10); reapplyExposure checks it again under the lock.
		if f.SignInProvider != "" {
			permitted = withoutSignInExcluded(permitted)
		}
		p := mesh
		if !slices.Contains(permitted, mesh) {
			if !slices.Contains(permitted, public) || !f.Visibility.Public() {
				continue
			}
			p = public
		}
		unlock := s.lock(f.Slug)
		cur, err := s.st.GetFlat(ctx, f.Slug)
		if err == nil {
			err = s.reapplyExposure(ctx, cur, p, false)
		}
		unlock()
		if err != nil {
			s.Event(ctx, f.Slug, "warn", "exposure", fmt.Sprintf("retrying %s after a key change: %v", p, err), nil)
		}
	}
}

// reapplyExposure re-serves f's current private routes, and the public
// routes its approved exposure already uses, and reports whether provider's
// route opened. Only an explicit public grant may add the provider to that set;
// a key-change retry must leave publicGrant false.
func (s *Service) reapplyExposure(ctx context.Context, f store.Flat, provider ProviderID, publicGrant bool) error {
	ln, ok := s.lifecycleNet()
	if !ok || s.state(f.Slug).cur.Load() == nil {
		return nil
	}
	permitted, err := s.permittedIDs(ctx, f.Slug)
	if err != nil {
		return err
	}
	req := ExposureRequest{
		Slug: f.Slug, Host: f.Slug, Visibility: "private", Audience: AudienceCurrent,
		Handler: s.siteHandler(f.Slug, false), Permitted: privateProviders(permitted),
	}
	if f.Visibility.Public() {
		// The provider manager records one status per host, so re-issue the
		// public request to keep the public endpoints observable, limited to
		// the explicitly granted provider and those the last exposure used. Degraded,
		// unavailable and failed endpoints stay in that request: re-serving a
		// registered route is idempotent, and a provider whose last open
		// failed is retried as part of the approved exposure, as a redeploy
		// or restart would. A stopped sibling is left out; explicitly granting
		// that provider again may reopen it.
		observer, ok := s.cfg.Lifecycle.(LifecycleObserver)
		if !ok {
			return errors.New("cannot read the current public routes")
		}
		status, err := observer.ExposureStatus(ctx, f.Slug)
		if err != nil {
			return fmt.Errorf("read current routes: %w", err)
		}
		// The Portal route carries the stored setting, and while sign-in is on no other public provider serves the
		// flat, also when a stored grant permits one (docs/spec/portal-sign-in.md, rules 10 and 38).
		if req.SignIn = s.portalSignIn(ctx, f.Slug); req.SignIn.On() {
			permitted = withoutSignInExcluded(permitted)
		}
		serving := req.Permitted
		if publicGrant && slices.Contains(permitted, provider) {
			serving = append(serving, provider)
		}
		for _, ep := range status.Endpoints {
			if PublicProvider(ep.Provider) && ep.Audience == AudienceCurrent && ep.Host == f.Slug &&
				slices.Contains(permitted, ep.Provider) && !slices.Contains(serving, ep.Provider) &&
				ep.State != "" && ep.State != "stopped" {
				serving = append(serving, ep.Provider)
			}
		}
		if len(serving) > len(req.Permitted) {
			req.Visibility, req.Handler, req.PrivateHandler, req.Permitted = "public", s.siteHandler(f.Slug, true), s.siteHandler(f.Slug, false), serving
			if req.Hidden, err = s.portalHidden(ctx, f.Slug); err != nil {
				return err
			}
		}
	}
	res, err := ln.ServeExposure(ctx, req)
	if privateRegistrationOpened(res, f.Slug, AudienceCurrent) {
		s.state(f.Slug).privateServed = true
	}
	for _, ep := range res.Endpoints {
		if ep.Provider == provider && ep.Host == f.Slug && ep.Audience == AudienceCurrent && ep.Configured && ep.Permitted && privateRouteOpen(ep.State) {
			if err != nil {
				s.Event(ctx, f.Slug, "warn", "exposure", string(provider)+" route opened; another route reported: "+err.Error(), nil)
			}
			return nil
		}
	}
	// portal.require_auth refuses the Portal route of a flat without sign-in: that is the answer, not a failure of
	// the open (docs/spec/portal-require-auth.md, rules 19 and 20). A failure of another provider stays the answer,
	// so the refusal does not hide it.
	for _, ep := range res.Endpoints {
		if ep.Provider == provider && ep.Host == f.Slug && ep.Audience == AudienceCurrent && PortalAuthRefusal(ep) && onlyPortalAuth(err) {
			return &PortalAuthError{Detail: ep.Detail}
		}
	}
	if err == nil {
		err = fmt.Errorf("no %s route opened", provider)
	}
	return err
}

// privateRouteOpen recognizes the states of a registered private route, as
// privateRegistrationOpened does.
func privateRouteOpen(state string) bool {
	switch state {
	case "ready", "starting", "needs-login", "key-expiring":
		return true
	}
	return false
}

func (s *Service) resumeApplying(ctx context.Context) {
	as, err := s.st.ListApprovals(ctx, "applying")
	if err != nil {
		s.logf("resume approvals: %v", err)
		return
	}
	for _, a := range as {
		if a.AuthorizedAt == nil || a.DecidedBy == "" {
			_ = s.st.FinishApproval(ctx, a.ID, "failed", "legacy applying approval lacks validated operator decision; request fresh approval", s.now())
			continue
		}
		if _, err := s.finishApplying(ctx, a); err != nil {
			s.logf("resume approval %s: %v", a.ID, err)
		}
	}
}

func (s *Service) finishApplying(ctx context.Context, a store.Approval) (store.Approval, error) {
	var receipt ApprovalExecution
	if json.Unmarshal(a.ResultData, &receipt) == nil && receipt.Status == "applied" {
		receipt.Status = "approved"
		if a.Action == "delete_version" {
			receipt.CleanupPending = false
		}
		raw, _ := json.Marshal(receipt)
		msg := "visibility applied"
		if (a.Action == "publish" || a.Action == "create_version") && receipt.Version > 0 {
			msg = fmt.Sprintf("saved version %d", receipt.Version)
		}
		if a.Action == "delete_version" {
			msg = fmt.Sprintf("deleted version %d", receipt.Version)
		}
		if a.Action == actionSetSignIn {
			var err error
			if msg, err = s.resumeSignIn(ctx, a); err != nil {
				return a, err
			}
		}
		if err := s.st.FinishApprovalData(ctx, a.ID, "approved", msg, raw, s.now()); err != nil {
			return a, err
		}
		s.agentDecisionEvent(ctx, a, msg)
		s.notifyApproval(ctx, eventApprovalDecided, "approved", a)
		return s.st.GetApproval(ctx, a.ID)
	}

	if dep, ok, err := s.st.DeploymentByApproval(ctx, a.ID); err != nil {
		return a, err
	} else if ok {
		msg := fmt.Sprintf("version %d is live (was %d)", dep.Version, dep.Previous)
		dto := ApprovalExecution{Status: "approved", Version: dep.Version, DataImpact: "none", HealthData: "isolated_copy", LiveData: "untouched"}
		if v, err := s.st.GetVersion(ctx, a.Flat, dep.Version); err == nil && v.Kind == "server" {
			dto.DataImpact, dto.LiveData = "runtime_start", "runtime_may_write"
		}
		var params rollbackParams
		_ = json.Unmarshal(a.Params, &params)
		if params.RestoreData {
			dto.DataImpact, dto.LiveData = "restore_data", "restored"
		}
		raw, _ := json.Marshal(dto)
		if err := s.st.FinishApprovalData(ctx, a.ID, "approved", msg, raw, s.now()); err != nil {
			return a, err
		}
		s.agentDecisionEvent(ctx, a, msg)
		s.notifyApproval(ctx, eventApprovalDecided, "approved", a)
		return s.st.GetApproval(ctx, a.ID)
	}
	res, err := s.applyApproval(ctx, a)
	if err == nil {
		lifecyclePhase(ctx, "after_live_before_finalize", a.Flat, a.ID)
	}
	status, result := "approved", res.Message
	if err != nil {
		status, result = "failed", err.Error()
	}
	dto := ApprovalExecution{Status: status, CleanupPending: res.CleanupPending, Version: res.Version, DataImpact: res.DataImpact, HealthData: res.HealthData, LiveData: res.LiveData}
	if dto.DataImpact == "" {
		dto.DataImpact, dto.HealthData, dto.LiveData = "none", "not_run", "untouched"
	}
	if err != nil {
		dto.FailureCode = failureCode(err)
		var de *DeployError
		if errors.As(err, &de) {
			dto.DataImpact, dto.HealthData, dto.LiveData = de.DataImpact, de.HealthData, de.LiveData
			if dto.DataImpact == "" {
				dto.DataImpact, dto.HealthData, dto.LiveData = "none", "isolated_copy", "untouched"
			}
		}
	}
	raw, _ := json.Marshal(dto)
	if derr := s.st.FinishApprovalData(ctx, a.ID, status, result, raw, s.now()); derr != nil {
		return a, derr
	}
	if a.Action != "delete" || err != nil {
		s.Event(ctx, a.Flat, "info", "approval", fmt.Sprintf("%s %s by %s: %s", a.Action, status, DeciderText(a.DecidedBy), result), nil)
	}
	s.notifyApproval(ctx, eventApprovalDecided, status, a)
	out, gerr := s.st.GetApproval(ctx, a.ID)
	if gerr != nil {
		return out, gerr
	}
	return out, err
}

// agentDecisionEvent writes the decision event of an approval that a
// restart finalized from its receipt or deployment, as the normal path of
// finishApplying writes it. Only agent decisions get one: operator
// decisions finalized this way keep writing none.
func (s *Service) agentDecisionEvent(ctx context.Context, a store.Approval, msg string) {
	if _, ok := ParseAgentDecider(a.DecidedBy); !ok || a.Action == "delete" {
		return
	}
	s.Event(ctx, a.Flat, "info", "approval", fmt.Sprintf("%s approved by %s: %s", a.Action, DeciderText(a.DecidedBy), msg), nil)
}

func (s *Service) applyApproval(ctx context.Context, a store.Approval) (ActionResult, error) {
	switch a.Action {
	case "delete":
		via := applyVia(a)
		if via == ViaAutopilot {
			// The signin.revoke row of the deletion names the agent, as visibility.set does (audit events, rule 5).
			ctx = WithAuditActor(ctx, DeciderText(a.DecidedBy))
		}
		return s.applyDelete(ctx, a.Flat, via, a.ID)
	case "set_visibility":
		return s.applyVisibilityApproval(ctx, a)
	case "publish", "create_version":
		return s.applyPublishApproval(ctx, a)
	case "delete_version":
		return s.applyDeleteVersionApproval(ctx, a)
	case "activate":
		return s.applyActivateApproval(ctx, a)
	case "rollback", "restore_data":
		return s.applyRollbackApproval(ctx, a)
	case actionSetSignIn:
		return s.applySignInApproval(ctx, a)
	default:
		return ActionResult{}, fmt.Errorf("unknown action %q", a.Action)
	}
}

func mismatch(frozen, current, what string) error {
	return fmt.Errorf("%w: %w: %s changed after the request (approval has %s, current is %s)", ErrConflict, ErrStaleApproval, what, frozen, current)
}

func (s *Service) applyPublishApproval(ctx context.Context, a store.Approval) (ActionResult, error) {
	var p publishParams
	if err := json.Unmarshal(a.Params, &p); err != nil {
		return ActionResult{}, err
	}
	var frozen map[string]json.RawMessage
	if err := json.Unmarshal(a.Params, &frozen); err != nil {
		return ActionResult{}, err
	}
	live, hasLive := frozen["expected_live"]
	if !hasLive || string(live) == "null" {
		return ActionResult{}, fmt.Errorf("%w: %w: this approval does not record the frozen live version (older Flats approvals lack this state); request a new create_version approval", ErrConflict, ErrStaleApproval)
	}
	unlock, err := s.lockStorage(a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	defer unlock()
	f, err := s.st.GetFlat(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	latest, hasLatest, err := s.latestVersion(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if f.LiveVersion != p.ExpectedLive {
		return ActionResult{}, mismatch(strconv.Itoa(p.ExpectedLive), strconv.Itoa(f.LiveVersion), "live version")
	}
	if latest.Number != p.BaseVersion {
		return ActionResult{}, mismatch(strconv.Itoa(p.BaseVersion), strconv.Itoa(latest.Number), "the latest version")
	}
	if string(f.Visibility.Canonical()) != p.Visibility {
		return ActionResult{}, mismatch(p.Visibility, string(f.Visibility.Canonical()), "visibility")
	}
	if err := signInStale(a.Flat, p.SignInSeq, f); err != nil {
		return ActionResult{}, err
	}
	providers, err := s.providerKey(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if providers != p.Providers {
		return ActionResult{}, mismatch(p.Providers, providers, providerKeyWhat)
	}
	draft, err := s.st.GetDraft(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if draft.Revision != p.Revision || draft.Hash != p.Hash {
		return ActionResult{}, mismatch(fmt.Sprint(p.Revision)+":"+p.Hash, fmt.Sprint(draft.Revision)+":"+draft.Hash, "draft")
	}
	rev, err := s.st.GetDraftRevision(ctx, a.Flat, p.Revision)
	if err != nil {
		return ActionResult{}, err
	}
	if rev.Hash != p.Hash || rev.Pruned {
		return ActionResult{}, fmt.Errorf("%w: draft revision %d no longer matches the approved snapshot", ErrConflict, p.Revision)
	}
	if err := s.checkCandidateType(ctx, f, rev.Manifest, fmt.Sprintf("draft revision %d", rev.Revision)); err != nil {
		return ActionResult{}, err
	}
	if hasLatest && latest.Hash == rev.Hash {
		return ActionResult{}, fmt.Errorf("%w: %w", ErrConflict, ErrUnchangedContent)
	}
	if err := s.verifyContent(a.Flat, versionFromRevision(rev)); err != nil {
		return ActionResult{}, err
	}
	return s.saveVersionFromDraft(ctx, f, rev, a.ID, applyVia(a))
}

func (s *Service) saveVersionFromDraft(ctx context.Context, f store.Flat, rev store.DraftRevision, approvalID string, via Via) (ActionResult, error) {
	// A stored slug is already valid; the explicit separator checks keep the
	// version directory's path guard visible next to the paths it protects.
	if err := slug.Validate(f.Slug); err != nil {
		return ActionResult{}, invalid(err)
	}
	if strings.Contains(f.Slug, "..") || strings.ContainsAny(f.Slug, `/\`) {
		return ActionResult{}, invalidf("flat slug %q is not a plain directory name", f.Slug)
	}
	if err := s.checkVersionQuota(ctx, f); err != nil {
		return ActionResult{}, err
	}
	if err := s.checkVersionDiskQuota(f.Slug, rev.Size); err != nil {
		return ActionResult{}, err
	}
	candidate := versionFromRevision(rev)
	n, err := s.st.NextVersionNumber(ctx, f.Slug)
	if err != nil {
		return ActionResult{}, err
	}
	lifecyclePhase(ctx, "after_allocation_before_live", f.Slug, approvalID)
	dir := s.versionDir(f.Slug, n)
	if err := os.RemoveAll(dir); err != nil {
		return ActionResult{}, err
	}
	if err := copyTree(s.draftRevDir(f.Slug, rev.Revision), dir); err != nil {
		os.RemoveAll(dir)
		return ActionResult{}, err
	}
	now := s.now()
	v := candidate
	v.Number = n
	v.Published = true
	v.Role = "published"
	v.Revision = 0
	v.CreatedAt = now
	raw, _ := json.Marshal(ApprovalExecution{
		Status:     "applied",
		Version:    n,
		DataImpact: "none",
		HealthData: "not_run",
		LiveData:   "untouched",
	})
	// Recheck after copying, so a quota lowered while staging cannot admit a version.
	if err := s.checkVersionQuota(ctx, f); err != nil {
		os.RemoveAll(dir)
		return ActionResult{}, err
	}
	if err := s.checkVersionDiskQuota(f.Slug, 0); err != nil {
		os.RemoveAll(dir)
		return ActionResult{}, err
	}
	if err := s.st.CommitVersion(ctx, v, rev.Revision, approvalID, raw, now); err != nil {
		os.RemoveAll(dir)
		return ActionResult{}, err
	}
	s.Event(ctx, f.Slug, "info", "version", fmt.Sprintf("saved version %d from draft revision %d via %s", n, rev.Revision, surface(ctx, via)), map[string]int{"version": n, "revision": rev.Revision})
	s.pruneVersions(ctx, f.Slug)
	fv, _ := s.st.GetFlat(ctx, f.Slug)
	view := s.view(ctx, fv)
	return ActionResult{
		Status:     "done",
		Flat:       &view,
		Version:    n,
		Message:    fmt.Sprintf("saved version %d", n),
		DataImpact: "none",
		HealthData: "not_run",
		LiveData:   "untouched",
	}, nil
}

// publishRevision makes rev the next live version. kind is "publish" for
// an approved publish and "save" for a document, which needs no approval.
func (s *Service) publishRevision(ctx context.Context, f store.Flat, rev store.DraftRevision, approvalID string, via Via, kind string) (DeployResult, error) {
	candidate := versionFromRevision(rev)
	lifecyclePhase(ctx, "before_health", f.Slug, approvalID)
	env, err := s.captureEnvironment(ctx, f.Slug, candidate)
	if err != nil {
		return DeployResult{}, &DeployError{Version: candidate.Number, Previous: f.LiveVersion, Cause: err, Data: dataUntouched, DataImpact: "none", HealthData: "not_run", LiveData: "untouched"}
	}
	h, err := s.checkIsolated(ctx, f, candidate, env)
	if err != nil {
		return DeployResult{}, err
	}
	lifecyclePhase(ctx, "after_health", f.Slug, approvalID)
	n, err := s.st.NextVersionNumber(ctx, f.Slug)
	if err != nil {
		return DeployResult{}, err
	}
	lifecyclePhase(ctx, "after_allocation_before_live", f.Slug, approvalID)
	dir := s.versionDir(f.Slug, n)
	if err := os.RemoveAll(dir); err != nil {
		return DeployResult{}, err
	}
	if err := copyTree(s.draftRevDir(f.Slug, rev.Revision), dir); err != nil {
		os.RemoveAll(dir)
		return DeployResult{}, err
	}
	v := candidate
	v.Number = n
	v.Published = true
	v.Role = "published"
	v.Revision = 0
	v.CreatedAt = s.now()
	// A document keeps no data snapshots: it has no rollback or restore.
	if kind != "save" {
		if snap, serr := s.snapshotDB(f.Slug, n, f.LiveVersion); serr != nil {
			s.Event(ctx, f.Slug, "warn", "snapshot", "could not snapshot the database before publish: "+serr.Error(), nil)
		} else if snap != "" {
			s.Event(ctx, f.Slug, "info", "snapshot", fmt.Sprintf("saved database snapshot %s before publishing version %d", snap, n), nil)
		}
	}
	lf := s.state(f.Slug)
	lf.bindUID(f.ID)
	d, err := s.buildWithEnvironment(ctx, f.Slug, v, s.dataDirOf(f.Slug), env, lf.liveSink())
	if err != nil {
		os.RemoveAll(dir)
		return DeployResult{}, &DeployError{Version: n, Previous: f.LiveVersion, Cause: err, Data: "Runtime startup used live data and may have changed it.", DataImpact: "runtime_start", HealthData: "isolated_copy", LiveData: "runtime_may_write"}
	}
	res, err := s.activate(ctx, f, d, h, kind, via, approvalID, time.Now())
	var de *DeployError
	committed := err == nil || (errors.As(err, &de) && de.Committed)
	if !committed {
		if d.inst != nil {
			d.inst.Stop()
		}
		os.RemoveAll(dir)
		return DeployResult{}, err
	}
	ctx = context.WithoutCancel(ctx)
	if cur, err := s.st.GetDraft(ctx, f.Slug); err == nil && cur.Revision == rev.Revision && cur.Hash == rev.Hash {
		cur.Dirty = false
		cur.BaseVersion = n
		cur.UpdatedAt = s.now()
		_ = s.st.PutDraft(ctx, cur)
	}
	return res, err
}

func versionFromRevision(r store.DraftRevision) store.Version {
	return store.Version{
		Flat: r.Flat, Revision: r.Revision, Hash: r.Hash, Size: r.Size, Files: r.Files,
		Kind: r.Kind, Manifest: r.Manifest, GitSHA: r.GitSHA, GitDirty: r.GitDirty,
		Message: r.Message, CreatedAt: r.CreatedAt, Screenshot: r.Screenshot, Pruned: r.Pruned,
		Published: false, Role: "draft",
	}
}

func (s *Service) applyActivateApproval(ctx context.Context, a store.Approval) (ActionResult, error) {
	var p activateParams
	if err := json.Unmarshal(a.Params, &p); err != nil {
		return ActionResult{}, err
	}
	unlock, err := s.lockStorage(a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	defer unlock()
	f, err := s.st.GetFlat(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if f.LiveVersion != p.ExpectedLive {
		return ActionResult{}, mismatch(strconv.Itoa(p.ExpectedLive), strconv.Itoa(f.LiveVersion), "the live version")
	}
	if string(f.Visibility.Canonical()) != p.Visibility {
		return ActionResult{}, mismatch(p.Visibility, string(f.Visibility.Canonical()), "visibility")
	}
	if err := signInStale(a.Flat, p.SignInSeq, f); err != nil {
		return ActionResult{}, err
	}
	providers, err := s.providerKey(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if providers != p.Providers {
		return ActionResult{}, mismatch(p.Providers, providers, providerKeyWhat)
	}
	v, err := s.st.GetVersion(ctx, a.Flat, p.Version)
	if err != nil {
		return ActionResult{}, err
	}
	if v.Hash != p.Hash {
		return ActionResult{}, fmt.Errorf("%w: version %d no longer matches the approved snapshot", ErrConflict, p.Version)
	}
	if err := s.checkCandidateType(ctx, f, v.Manifest, fmt.Sprintf("version %d", v.Number)); err != nil {
		return ActionResult{}, err
	}
	if err := s.verifyContent(a.Flat, v); err != nil {
		return ActionResult{}, err
	}
	kind := "deploy"
	if f.LiveVersion == p.Version {
		kind = "redeploy"
	}
	res, err := s.deployLocked(ctx, f, p.Version, kind, applyVia(a), a.ID)
	if err != nil {
		return ActionResult{}, err
	}
	return ActionResult{Status: "done", Flat: &res.Flat, Version: res.Version, Message: fmt.Sprintf("version %d is live", res.Version), DataImpact: res.DataImpact, HealthData: res.HealthData, LiveData: res.LiveData}, nil
}

func (s *Service) applyRollbackApproval(ctx context.Context, a store.Approval) (ActionResult, error) {
	var p rollbackParams
	if err := json.Unmarshal(a.Params, &p); err != nil {
		return ActionResult{}, err
	}
	unlock, err := s.lockStorage(a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	defer unlock()
	f, err := s.st.GetFlat(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if f.LiveVersion != p.ExpectedLive {
		return ActionResult{}, mismatch(strconv.Itoa(p.ExpectedLive), strconv.Itoa(f.LiveVersion), "the live version")
	}
	if string(f.Visibility.Canonical()) != p.Visibility {
		return ActionResult{}, mismatch(p.Visibility, string(f.Visibility.Canonical()), "visibility")
	}
	if err := signInStale(a.Flat, p.SignInSeq, f); err != nil {
		return ActionResult{}, err
	}
	providers, err := s.providerKey(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if providers != p.Providers {
		return ActionResult{}, mismatch(p.Providers, providers, providerKeyWhat)
	}
	v, err := s.st.GetVersion(ctx, a.Flat, p.Version)
	if err != nil {
		return ActionResult{}, err
	}
	if v.Hash != p.Hash {
		return ActionResult{}, mismatch(p.Hash, v.Hash, "version hash")
	}
	if err := s.checkCandidateType(ctx, f, v.Manifest, fmt.Sprintf("version %d", v.Number)); err != nil {
		return ActionResult{}, err
	}
	if err := s.verifyContent(a.Flat, v); err != nil {
		return ActionResult{}, err
	}
	var res DeployResult
	if p.RestoreData {
		hash, hashErr := snapshotHash(filepath.Join(s.snapshotDir(a.Flat), p.Snapshot))
		if hashErr != nil {
			return ActionResult{}, hashErr
		}
		if hash != p.SnapshotHash {
			return ActionResult{}, mismatch(p.SnapshotHash, hash, "restore snapshot")
		}
		kind := "rollback"
		if a.Action == "restore_data" {
			kind = "restore"
		}
		res, err = s.restoreLocked(ctx, f, p.Snapshot, p.Version, kind, applyVia(a), a.ID)
	} else {
		res, err = s.rollbackLocked(ctx, f, p.Version, false, applyVia(a), a.ID)
	}
	if err != nil {
		return ActionResult{}, err
	}
	msg := fmt.Sprintf("rolled back to version %d", res.Version)
	if p.RestoreData {
		msg += " and restored its database snapshot"
	}
	return ActionResult{Status: "done", Flat: &res.Flat, Version: res.Version, Message: msg, DataImpact: res.DataImpact, HealthData: res.HealthData, LiveData: res.LiveData}, nil
}

func (s *Service) applyVisibilityApproval(ctx context.Context, a store.Approval) (ActionResult, error) {
	var p visibilityParams
	if err := json.Unmarshal(a.Params, &p); err != nil {
		return ActionResult{}, err
	}
	if p.Providers == "" || p.From == "" {
		return ActionResult{}, fmt.Errorf("%w: %w: legacy visibility approval lacks frozen access policy; request fresh approval", ErrConflict, ErrStaleApproval)
	}
	target := store.Visibility(p.Visibility).Canonical()
	if !target.Valid() || (target != store.Private && target != store.Public) {
		return ActionResult{}, invalidf("unknown visibility %q", p.Visibility)
	}
	access := ""
	if target.Public() {
		// A request stored before access levels never grants edit.
		access = store.AccessView
		if p.AccessSeq != nil && p.Access != "" {
			access = p.Access
		}
		if access != store.AccessView && access != store.AccessEdit {
			return ActionResult{}, invalidf("unknown public access %q", p.Access)
		}
	}
	if access == store.AccessEdit {
		s.publicEditMu.Lock()
		defer s.publicEditMu.Unlock()
	}
	unlock := s.lock(a.Flat)
	defer unlock()
	f, err := s.st.GetFlat(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	// A frozen flat ID (documents and designs) covers that flat and not
	// one revision: a rename keeps the ID, a flat created again under a
	// deleted slug has another. Without it the live version is frozen.
	if p.FlatID != "" && p.FlatID != f.ID {
		return ActionResult{}, fmt.Errorf("%w: %w: flat %s was deleted and created again after the request; request a new visibility change", ErrConflict, ErrStaleApproval, a.Flat)
	}
	if string(f.Visibility.Canonical()) != p.From {
		return ActionResult{}, mismatch(p.From, string(f.Visibility.Canonical()), "visibility")
	}
	// Any change of visibility or level since the request, even one that
	// came back to the same pair, makes it stale.
	if p.AccessSeq != nil && *p.AccessSeq != f.AccessSeq {
		return ActionResult{}, fmt.Errorf("%w: %w: the visibility or public access level changed after the request (it was %s, now %s); request a new visibility change",
			ErrConflict, ErrStaleApproval, visibilityLabel(store.Visibility(p.From), p.FromAccess), visibilityLabel(f.Visibility.Canonical(), f.PublicAccess))
	}
	if err := signInStale(a.Flat, p.SignInSeq, f); err != nil {
		return ActionResult{}, err
	}
	if p.FlatID == "" {
		expected := 0
		if p.ExpectedLive != nil {
			expected = *p.ExpectedLive
		}
		if f.LiveVersion != expected {
			return ActionResult{}, mismatch(strconv.Itoa(expected), strconv.Itoa(f.LiveVersion), "the live version")
		}
	}
	providers, err := s.providerKey(ctx, a.Flat)
	if err != nil {
		return ActionResult{}, err
	}
	if providers != p.Providers {
		return ActionResult{}, mismatch(p.Providers, providers, providerKeyWhat)
	}
	if f.Visibility.Canonical() == target && f.PublicAccess == access {
		res := ActionResult{Status: "done", Message: "visibility unchanged"}
		if note := s.repairLevelLocked(ctx, f); note != "" {
			res.Message += "; " + note
		}
		fv := s.view(ctx, f)
		res.Flat = &fv
		return res, nil
	}
	from := visibilityLabel(store.Visibility(p.From), f.PublicAccess)
	to := visibilityLabel(target, access)
	raw, _ := json.Marshal(ApprovalExecution{Status: "applied", DataImpact: "none", HealthData: "not_run", LiveData: "untouched"})
	if target.Public() {
		if f.LiveVersion == 0 {
			return ActionResult{}, fmt.Errorf("%w: publish and deploy a version before making this flat public", ErrConflict)
		}
		safePoint := 0
		// levelCtx carries the document worker's lease from its safe point,
		// so the level reaches the same worker (TECH 2.3 step 5).
		levelCtx := ctx
		if access == store.AccessEdit {
			t, err := s.flatType(ctx, f)
			if err != nil {
				return ActionResult{}, err
			}
			switch t {
			case contenttype.Board:
				safePoint, err = s.prepareSafePointLocked(ctx, a.Flat)
			case contenttype.Docs:
				var release func()
				levelCtx, release, safePoint, err = s.prepareDocsSafePointLocked(ctx, a.Flat)
				defer release()
			default:
				err = invalidf("only a board or a document can be edited by anyone")
			}
			if err != nil {
				return ActionResult{}, err
			}
		}
		next := f
		next.Visibility, next.PublicAccess, next.UpdatedAt = target, access, s.now()
		if f.Visibility.Public() {
			if err := s.st.CommitVisibility(ctx, next, f, a.ID, raw, s.visibilityAudit(ctx, a)); err != nil {
				return ActionResult{}, err
			}
			s.notifyVisibility(ctx, a, f, next)
		} else {
			// Before any route opens: a route of such a provider would serve the flat without a sign-in.
			if err := s.refuseSignInPublic(ctx, f); err != nil {
				return ActionResult{}, err
			}
			if err := s.publicAvailable(ctx, a.Flat); err != nil {
				return ActionResult{}, err
			}
			if err := s.ensureExposure(ctx, next); err != nil {
				return ActionResult{}, s.rollbackPublicExposure(ctx, f, err)
			}
			if err := s.st.CommitVisibility(ctx, next, f, a.ID, raw, s.visibilityAudit(ctx, a)); err != nil {
				return ActionResult{}, s.rollbackPublicExposure(ctx, f, signInConflict(a.Flat, err))
			}
			s.notifyVisibility(ctx, a, f, next)
		}
		next.AccessSeq++
		note := s.applyLevelLocked(levelCtx, a.Flat, access, next.AccessSeq)
		msg := fmt.Sprintf("visibility %s -> %s", from, to)
		if safePoint > 0 {
			msg += fmt.Sprintf("; safe point revision %d is pinned", safePoint)
		}
		s.Event(ctx, a.Flat, "info", "visibility", msg, nil)
		s.notifyDesign(a.Flat, 0, 0, nil) // an open canvas shows the new visibility
		res := ActionResult{Status: "done", Message: "visibility changed to " + to}
		if safePoint > 0 {
			res.Message += fmt.Sprintf("; safe point revision %d is pinned", safePoint)
		}
		if note != "" {
			res.Message += "; " + note
		}
		if refused := s.portalRefusalNote(ctx, a.Flat); refused != "" {
			res.Message += "; " + refused
		}
		fv := s.view(ctx, next)
		res.Flat, res.Notice = &fv, fv.PublicNotice
		return res, nil
	}
	if err := s.stopPublicConfirmed(ctx, a.Flat); err != nil {
		return ActionResult{}, err
	}
	next := f
	next.Visibility, next.PublicAccess, next.UpdatedAt = store.Private, "", s.now()
	if err := s.st.CommitVisibility(ctx, next, f, a.ID, raw, s.visibilityAudit(ctx, a)); err != nil {
		return ActionResult{}, err
	}
	s.notifyVisibility(ctx, a, f, next)
	next.AccessSeq++
	note := s.applyLevelLocked(ctx, a.Flat, "", next.AccessSeq)
	s.stopPublicRedirects(a.Flat)
	if err := s.ensureExposure(ctx, next); err != nil {
		s.Event(ctx, a.Flat, "error", "exposure", err.Error(), nil)
		fv := s.view(ctx, next)
		return ActionResult{Status: "done", Flat: &fv, Notice: "Visibility is Private, but its private route needs attention: " + err.Error(), Message: "visibility changed to private; private exposure needs attention"}, nil
	}
	s.Event(ctx, a.Flat, "info", "visibility", fmt.Sprintf("visibility %s -> private", from), nil)
	s.notifyDesign(a.Flat, 0, 0, nil)
	fv := s.view(ctx, next)
	res := ActionResult{Status: "done", Flat: &fv, Message: "visibility changed to private"}
	if note != "" {
		res.Message += "; " + note
	}
	return res, nil
}

// rollbackPublicExposure restores the previous private policy after a failed
// Private-to-Public apply. Keep teardown and restore failures in the returned
// chain so an unconfirmed public route is never hidden by the initial error.
func (s *Service) rollbackPublicExposure(ctx context.Context, previous store.Flat, cause error) error {
	var rollback []error
	if err := s.stopPublicConfirmed(ctx, previous.Slug); err != nil {
		rollback = append(rollback, fmt.Errorf("rollback public exposure: %w", err))
	}
	if err := s.ensureExposure(ctx, previous); err != nil {
		rollback = append(rollback, fmt.Errorf("restore private exposure: %w", err))
	}
	if len(rollback) == 0 {
		return cause
	}
	return errors.Join(append([]error{cause}, rollback...)...)
}

func (s *Service) stopPublicConfirmed(ctx context.Context, slugName string) error {
	s.mu.Lock()
	var aliases []string
	for old, r := range s.redir {
		if r.cur == slugName && r.public {
			aliases = append(aliases, old)
		}
	}
	s.mu.Unlock()
	for _, old := range aliases {
		if err := s.stopPublicRoutes(ctx, old); err != nil {
			return err
		}
	}
	return s.stopPublicRoutes(ctx, slugName)
}

// stopPublicRoutes acts on one exact registration (current or rename alias).
func (s *Service) stopPublicRoutes(ctx context.Context, slugName string) error {
	if ln, ok := s.lifecycleNet(); ok {
		res, err := ln.StopPublicRoutes(ctx, slugName)
		if err != nil {
			return fmt.Errorf("%w: %w: stop public routes: %w", ErrConflict, ErrPublicStopUnconfirmed, err)
		}
		if len(res.Unconfirmed) > 0 {
			names := make([]string, 0, len(res.Unconfirmed))
			for _, p := range res.Unconfirmed {
				names = append(names, string(p))
			}
			return fmt.Errorf("%w: %w: public routes still reachable: %s", ErrConflict, ErrPublicStopUnconfirmed, strings.Join(names, ", "))
		}
		s.revokeRoute("public:" + slugName)
		s.state(slugName).publicServed = false
		return nil
	}
	lf := s.state(slugName)
	if lf.publicServed && s.cfg.Public != nil {
		if err := s.cfg.Public.Stop(slugName); err != nil {
			return fmt.Errorf("%w: %w: stop public exposure: %w", ErrConflict, ErrPublicStopUnconfirmed, err)
		}
		lf.publicServed = false
	}
	s.revokeRoute("public:" + slugName)
	return nil
}

func (s *Service) ensureLifecycle(ctx context.Context, f store.Flat, ln LifecycleNet) error {
	lf := s.state(f.Slug)
	if lf.cur.Load() == nil {
		if f.Visibility.Public() && (!f.CreatedPublicInstance || f.LiveVersion > 0) {
			return fmt.Errorf("%w: no current runtime is serving", ErrNotDeployed)
		}
		return nil
	}
	permitted, err := s.permittedIDs(ctx, f.Slug)
	if err != nil {
		return err
	}
	if !f.Visibility.Public() {
		permitted = privateProviders(permitted)
	}
	// Each open of the Portal route carries the stored setting (docs/spec/portal-sign-in.md, rule 38), and while
	// sign-in is on no other public provider serves the flat (rule 10).
	var signIn *PortalSignIn
	if f.Visibility.Public() {
		if signIn = s.portalSignIn(ctx, f.Slug); signIn.On() {
			permitted = withoutSignInExcluded(permitted)
		}
		private := privatePreflightProviders(permitted)
		res, err := ln.ServeExposure(ctx, ExposureRequest{Slug: f.Slug, Host: f.Slug, Visibility: "private", Audience: AudienceCurrent, Handler: s.siteHandler(f.Slug, false), Permitted: private})
		if privateRegistrationOpened(res, f.Slug, AudienceCurrent) {
			lf.privateServed = true
		}
		if err != nil {
			return fmt.Errorf("private exposure: %w", err)
		}
	}
	hidden := false
	if f.Visibility.Public() {
		if hidden, err = s.portalHidden(ctx, f.Slug); err != nil {
			return err
		}
	}
	res, err := ln.ServeExposure(ctx, ExposureRequest{
		Slug: f.Slug, Host: f.Slug, Visibility: string(f.Visibility.Canonical()),
		Audience: AudienceCurrent, Handler: s.siteHandler(f.Slug, f.Visibility.Public()), PrivateHandler: s.siteHandler(f.Slug, false),
		Permitted: permitted, Hidden: hidden, SignIn: signIn,
	})
	if privateRegistrationOpened(res, f.Slug, AudienceCurrent) {
		lf.privateServed = true
	}
	if err != nil {
		return fmt.Errorf("exposure: %w", err)
	}
	if f.Visibility.Public() {
		opened := false
		for _, ep := range res.Endpoints {
			if PublicProvider(ep.Provider) && slices.Contains(permitted, ep.Provider) && ep.Audience == AudienceCurrent && ep.Host == f.Slug && ep.Configured && ep.Permitted {
				// Serve registers public routes before asynchronous readiness. The
				// approved policy can commit now; Ready remains false while connecting.
				opened = opened || ep.State == "starting" || ((ep.State == "ready" || ep.State == "key-expiring") && ep.Ready)
			}
		}
		if !opened {
			return fmt.Errorf("%w: no current public route opened", ErrProviderNotReady)
		}
	}
	lf.privateServed = true
	lf.publicServed = f.Visibility.Public()
	return nil
}

// privateRegistrationOpened recognizes endpoint states returned after a route
// was registered. ServeExposure may return these endpoints together with an
// error when a sibling provider failed.
func privateRegistrationOpened(res ExposureResult, host string, audience ExposureAudience) bool {
	for _, ep := range res.Endpoints {
		if (ep.Provider == ProviderLocal || PrivateRouteProvider(ep.Provider)) && ep.Host == host && ep.Audience == audience && ep.Configured && ep.Permitted && privateRouteOpen(ep.State) {
			return true
		}
	}
	return false
}

func (s *Service) checkIsolated(ctx context.Context, f store.Flat, v store.Version, env *runtimeEnvironment) (HealthResult, error) {
	scratch := filepath.Join(s.flatDir(f.Slug), "health-check")
	_ = os.RemoveAll(scratch)
	defer os.RemoveAll(scratch)
	if v.Kind == "server" {
		if err := snapshotData(s.dataDirOf(f.Slug), scratch); err != nil {
			return HealthResult{}, &DeployError{Version: v.Number, Previous: f.LiveVersion, Cause: fmt.Errorf("copy data for health check: %w", err), Data: dataUntouched}
		}
	}
	d, err := s.buildWithEnvironment(ctx, f.Slug, v, scratch, env, s.state(f.Slug).checkSink())
	if err != nil {
		return HealthResult{}, &DeployError{Version: v.Number, Previous: f.LiveVersion, Cause: err, Data: dataUntouched}
	}
	h := healthCheck(d.handler, manifestOf(v).Health, d.redact)
	if d.inst != nil {
		d.inst.Stop()
	}
	t := contenttype.FromManifest(v.Manifest)
	shell := t == contenttype.Design || t == contenttype.Board || t == contenttype.Notebook || t == contenttype.Sheet
	if h.OK && shell {
		return h, nil // the shell is internal; the content type logs its creation
	}
	what := fmt.Sprintf("version %d", v.Number)
	if shell {
		what = "the " + typeNoun(t)
	} else if t == contenttype.Docs {
		what = "the saved document" // a document has no versions or Draft
	} else if !v.Published && v.Revision > 0 {
		what = fmt.Sprintf("draft revision %d", v.Revision)
	}
	s.Event(ctx, f.Slug, map[bool]string{true: "info", false: "error"}[h.OK], "health",
		fmt.Sprintf("health check of %s: GET %s -> %d in %dms %s", what, h.Path, h.Status, h.Millis, h.Error), h)
	if !h.OK {
		return h, &DeployError{Version: v.Number, Previous: f.LiveVersion, Health: h, Data: dataIsolated}
	}
	return h, nil
}

func (s *Service) saveDraftLocked(ctx context.Context, slugName string, files []bundle.File, meta SaveMeta, via Via) (store.Version, error) {
	f, err := s.st.GetFlat(ctx, slugName)
	if err != nil {
		return store.Version{}, err
	}
	next, err := s.st.NextDraftRevision(ctx, slugName)
	if err != nil {
		return store.Version{}, err
	}
	if meta.CheckRevision {
		current := 0
		if d, err := s.st.GetDraft(ctx, slugName); err == nil {
			current = d.Revision
		} else if !errors.Is(err, store.ErrNotFound) {
			return store.Version{}, err
		}
		if meta.ExpectedRevision != current {
			return store.Version{}, fmt.Errorf("%w: draft revision is %d", ErrConflict, current)
		}
	}
	dir := s.draftRevDir(slugName, next)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return store.Version{}, err
	}
	write := bundle.Write
	if meta.historical {
		write = bundle.WriteHistorical
	}
	res, err := write(files, dir)
	if err != nil {
		os.RemoveAll(dir)
		return store.Version{}, err
	}
	man, _ := json.Marshal(res.Manifest)
	now := s.now()
	rev := store.DraftRevision{
		Flat: slugName, Revision: next, Hash: res.Hash, Size: res.Size, Files: res.Files,
		Kind: res.Manifest.Kind, Manifest: man, GitSHA: meta.GitSHA, GitDirty: meta.GitDirty,
		Message: meta.Message, Screenshot: res.Manifest.Screenshot, CreatedAt: now,
	}
	if err := s.st.PutDraftRevision(ctx, rev); err != nil {
		os.RemoveAll(dir)
		return store.Version{}, err
	}
	baseVersion := f.LiveVersion
	dirty := true
	if latest, ok, err := s.latestVersion(ctx, slugName); err == nil && ok {
		baseVersion = latest.Number
		if latest.Hash == res.Hash {
			dirty = false
		}
	}
	created := now
	if cur, err := s.st.GetDraft(ctx, slugName); err == nil {
		created = cur.CreatedAt
	}
	if err := s.st.PutDraft(ctx, store.Draft{
		Flat: slugName, Revision: next, Hash: res.Hash, BaseVersion: baseVersion, Dirty: dirty,
		Size: res.Size, Files: res.Files, Kind: res.Manifest.Kind, Manifest: man,
		GitSHA: meta.GitSHA, GitDirty: meta.GitDirty, Message: meta.Message,
		UpdatedAt: now, CreatedAt: created,
	}); err != nil {
		return store.Version{}, err
	}
	if res.Manifest.Name != "" && f.Name == slugName {
		f.Name, f.UpdatedAt = res.Manifest.Name, now
		_ = s.st.UpdateFlat(ctx, f)
	}
	_ = s.st.Touch(ctx, slugName, now)
	if !meta.quiet {
		s.Event(ctx, slugName, "info", "draft", fmt.Sprintf("saved draft revision %d (%d files, %d bytes) via %s", next, res.Files, res.Size, surface(ctx, via)), map[string]any{"revision": next, "hash": res.Hash, "git_sha": meta.GitSHA})
	}
	s.pruneDraftRevisions(ctx, slugName, next)
	return versionFromRevision(rev), nil
}

func (s *Service) pruneDraftRevisions(ctx context.Context, slugName string, keep int) {
	pinned := map[int]bool{keep: true}
	for _, status := range []string{"pending", "applying"} {
		as, err := s.st.ListApprovals(ctx, status)
		if err != nil {
			return
		}
		for _, a := range as {
			if a.Flat != slugName {
				continue
			}
			var p struct {
				Revision int `json:"revision"`
			}
			_ = json.Unmarshal(a.Params, &p)
			if p.Revision > 0 {
				pinned[p.Revision] = true
			}
		}
	}
	if ps, err := s.st.ListPreviews(ctx, slugName); err == nil {
		for _, p := range ps {
			if p.Target == "draft" {
				pinned[p.Revision] = true
			}
		}
	} else {
		return
	}
	revs, err := s.st.ListDraftRevisions(ctx, slugName)
	if err != nil {
		return
	}
	for _, r := range revs {
		if r.Pruned || pinned[r.Revision] {
			continue
		}
		if err := os.RemoveAll(s.draftRevDir(slugName, r.Revision)); err == nil {
			_ = s.st.MarkDraftRevisionPruned(ctx, slugName, r.Revision)
		}
	}
}

func (s *Service) openDraftPreviewLocked(ctx context.Context, slugName string) (PreviewView, error) {
	d, err := s.st.GetDraft(ctx, slugName)
	if err != nil {
		return PreviewView{}, err
	}
	rev, err := s.st.GetDraftRevision(ctx, slugName, d.Revision)
	if err != nil {
		return PreviewView{}, err
	}
	if rev.Pruned {
		return PreviewView{}, fmt.Errorf("%w: draft revision %d was pruned", ErrConflict, rev.Revision)
	}
	if ps, err := s.st.ListPreviews(ctx, slugName); err != nil {
		return PreviewView{}, err
	} else if len(ps) >= maxPreviews {
		return PreviewView{}, fmt.Errorf("%w: %d previews are already open; close one first", ErrConflict, len(ps))
	}
	host, release := s.previewHost(slugName)
	defer release()
	dataDir := filepath.Join(s.flatDir(slugName), "previews", host)
	if rev.Kind == "server" {
		if err := snapshotData(s.dataDirOf(slugName), dataDir); err != nil {
			os.RemoveAll(dataDir)
			return PreviewView{}, fmt.Errorf("copy live data for preview: %w", err)
		}
	}
	built, err := s.build(ctx, slugName, versionFromRevision(rev), dataDir, s.state(slugName).previewSink())
	if err != nil {
		os.RemoveAll(dataDir)
		return PreviewView{}, err
	}
	p := &preview{host: host, flat: slugName, version: 0, handler: built.handler, inst: built.inst, dataDir: dataDir}
	now := s.now()
	p.last.Store(now.UnixMilli())
	h := s.previewHandler(p)
	stop := func() {
		if built.inst != nil {
			built.inst.Stop()
		}
		os.RemoveAll(dataDir)
	}
	url, err := s.servePreview(ctx, slugName, host, h)
	if err != nil {
		stop()
		return PreviewView{}, err
	}
	rec := store.Preview{Host: host, Flat: slugName, Version: 0, CreatedAt: now, LastAccess: now, Target: "draft", Revision: rev.Revision}
	if err := s.st.InsertPreview(ctx, rec); err != nil {
		_ = s.stopPreviewExposure(ctx, host)
		stop()
		return PreviewView{}, err
	}
	s.mu.Lock()
	s.prevs[host] = p
	s.mu.Unlock()
	s.Event(ctx, slugName, "info", "preview", fmt.Sprintf("preview of draft revision %d at %s", rev.Revision, url), nil)
	return s.previewView(ctx, rec), nil
}

func (s *Service) servePreview(ctx context.Context, slugName, host string, h http.Handler) (string, error) {
	if ln, ok := s.lifecycleNet(); ok {
		permitted, err := s.permittedIDs(ctx, slugName)
		if err != nil {
			return "", err
		}
		res, err := ln.ServeExposure(ctx, ExposureRequest{
			Slug: slugName, Host: host, Visibility: string(store.Private),
			Audience: AudienceDraft, Handler: h, Ephemeral: true, Permitted: privateProviders(permitted),
		})
		if err != nil {
			return "", err
		}
		if where := previewLocation(res.Endpoints, host, s.privateDefault()); where != "" {
			return where, nil
		}
		return s.cfg.Private.URL(host), nil
	}
	return s.cfg.Private.Serve(ctx, host, h, true)
}

// previewLocation describes where a preview opened, for its event. It picks
// the address as the preview list does: the host's private default, else
// the tailnet before loopback, because a loopback URL opens only on the host
// machine. A tailnet node that has not yet learned its MagicDNS name reports
// a placeholder URL; the event then names the host instead of keeping that
// placeholder.
func previewLocation(endpoints []ExposureEndpoint, host string, def ProviderID) string {
	var eps []ExposureEndpoint
	for _, ep := range endpoints {
		if ep.URL != "" && slices.Contains(previewOrder, ep.Provider) {
			eps = append(eps, ep)
		}
	}
	ep, ok := preferredRoute(eps, def, previewOrder)
	if !ok {
		return ""
	}
	if ep.Provider == ProviderTailscale && strings.Contains(ep.URL, "<tailnet>") {
		return "tailnet host " + host + " (address pending)"
	}
	return ep.URL
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

func (s *Service) migrateLegacyDrafts(ctx context.Context) error {
	vs, err := s.st.UnpublishedVersions(ctx)
	if err != nil {
		return err
	}
	for _, v := range vs {
		revs, err := s.st.ListDraftRevisions(ctx, v.Flat)
		if err != nil {
			return err
		}
		var rev store.DraftRevision
		for _, r := range revs {
			if r.LegacyNumber == v.Number {
				rev = r
				break
			}
		}
		if rev.Revision == 0 {
			next, err := s.st.NextDraftRevision(ctx, v.Flat)
			if err != nil {
				return err
			}
			rev = store.DraftRevision{Flat: v.Flat, Revision: next, Hash: v.Hash, Size: v.Size, Files: v.Files, Kind: v.Kind, Manifest: v.Manifest, GitSHA: v.GitSHA, GitDirty: v.GitDirty, Message: v.Message, Screenshot: v.Screenshot, CreatedAt: v.CreatedAt, Pruned: v.Pruned, LegacyNumber: v.Number}
			// Keep source bytes until both immutable metadata and mutable pointer commit.
			dst := s.draftRevDir(v.Flat, next)
			if !v.Pruned {
				if _, err := os.Stat(s.versionDir(v.Flat, v.Number)); err == nil {
					if err := os.RemoveAll(dst); err != nil {
						return err
					}
					if err := copyTree(s.versionDir(v.Flat, v.Number), dst); err != nil {
						return err
					}
				} else if os.IsNotExist(err) {
					// Recover the predecessor's rename-before-metadata window.
					recovered, e := bundle.FromDir(dst, bundle.Limits{MaxBytes: max(v.Size+1, s.UploadLimit())})
					rev.Pruned = e != nil || bundle.Hash(recovered) != v.Hash
				} else {
					return err
				}
			}
			if err := s.st.PutDraftRevision(ctx, rev); err != nil {
				return err
			}
		}
		if err := s.st.AdoptLegacyDraft(ctx, rev); err != nil {
			return err
		}
		// Originals are retained as migration evidence until a successful publish
		// reuses the number; the new current snapshot has its own immutable copy.
	}
	return nil
}

func privatePreflightProviders(ids []ProviderID) []ProviderID {
	private := privateProviders(ids)
	if !slices.Contains(ids, ProviderProxyPublic) {
		return private
	}
	return slices.DeleteFunc(private, func(id ProviderID) bool { return id == ProviderProxy })
}

func privateProviders(ids []ProviderID) []ProviderID {
	out := []ProviderID{ProviderLocal}
	for _, id := range ids {
		if PrivateRouteProvider(id) {
			out = append(out, id)
		}
	}
	return out
}

var ErrStaleApproval = errors.New("stale approval")
var ErrProviderNotReady = errors.New("provider not ready")
var ErrPublicStopUnconfirmed = errors.New("public stop unconfirmed")

// ApprovalExecution is persisted as Approval.result_data for transport serialization.
type ApprovalExecution struct {
	CleanupPending bool   `json:"cleanup_pending,omitempty"`
	Status         string `json:"status"`
	Version        int    `json:"version,omitempty"`
	FailureCode    string `json:"failure_code,omitempty"`
	DataImpact     string `json:"data_impact"`
	HealthData     string `json:"health_data"`
	LiveData       string `json:"live_data"`
}

func failureCode(err error) string {
	if category := ErrorCategory(err); category != "" {
		return category
	}
	return "apply_failed"
}

// ErrorCategories lists every value ErrorCategory can return except
// AutopilotErrorCategories. Agent refusal documentation
// (docs/agent/refusals.md) has one page per category.
var ErrorCategories = []string{
	"stale_approval", "public_stop_unconfirmed", "provider_not_permitted", "provider_unavailable",
	"runtime_unavailable", "unavailable", "provider_in_use", "not_deployed", "unchanged_content",
	"provider_not_ready", "config_overridden", "config_changed", "runtime_start_failed", "snapshot_failed",
	"health_check_failed", "edit_conflict", "document_capacity", "board_capacity", "notebook_capacity", "sheet_capacity", "public_edit_blocked", "conflict", "unauthenticated", "forbidden", "autopilot_self_decision", "not_docs", "not_design", "not_board", "not_notebook", "not_sheet", "no_revisions", "document_not_found", "not_found", "invalid",
}

// ErrorCategory defines cause precedence for persisted failures and transports.
func ErrorCategory(err error) string {
	switch {
	case errors.Is(err, ErrStaleApproval):
		return "stale_approval"
	// A failed rollback can join the original typed provider failure with an
	// unconfirmed public stop. The possibly reachable Public route is the
	// safety-critical outcome transports and receipts must surface first.
	case errors.Is(err, ErrPublicStopUnconfirmed):
		return "public_stop_unconfirmed"
	case errors.Is(err, ErrProviderNotPermitted):
		return "provider_not_permitted"
	case errors.Is(err, ErrProviderUnavailable):
		return "provider_unavailable"
	case errors.Is(err, ErrRuntimeUnavailable):
		return "runtime_unavailable"
	case errors.Is(err, ErrUnavailable):
		return "unavailable"
	case errors.Is(err, ErrProviderInUse):
		return "provider_in_use"
	case errors.Is(err, ErrNotDeployed):
		return "not_deployed"
	case errors.Is(err, ErrUnchangedContent):
		return "unchanged_content"
	case errors.Is(err, ErrProviderNotReady):
		return "provider_not_ready"
	case errors.Is(err, ErrConfigOverridden):
		return "config_overridden"
	case errors.Is(err, ErrConfigChanged):
		return "config_changed"
	case errors.Is(err, ErrSnapshotFailed):
		return "snapshot_failed"
	}
	var de *DeployError
	if errors.As(err, &de) {
		if de.Cause != nil {
			return "runtime_start_failed"
		}
		return "health_check_failed"
	}
	switch {
	case errors.Is(err, ErrEditConflict):
		return "edit_conflict"
	case errors.Is(err, ErrDocumentCapacity):
		return "document_capacity"
	case errors.Is(err, ErrBoardCapacity):
		return "board_capacity"
	case errors.Is(err, ErrNotebookCapacity):
		return "notebook_capacity"
	case errors.Is(err, ErrSheetCapacity):
		return "sheet_capacity"
	case errors.Is(err, ErrPublicEditBlocked):
		return "public_edit_blocked"
	case errors.Is(err, ErrAutopilotOff):
		return "autopilot_off"
	case errors.Is(err, ErrAutopilotNotAllowed):
		return "autopilot_not_allowed"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, ErrUnauthenticated):
		return "unauthenticated"
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	case errors.Is(err, ErrAutopilotSelfDecision):
		return "autopilot_self_decision"
	case errors.Is(err, ErrNotDocs):
		return "not_docs"
	case errors.Is(err, ErrNoRevisions):
		return "no_revisions"
	case errors.Is(err, ErrNotDesign):
		return "not_design"
	case errors.Is(err, ErrNotBoard):
		return "not_board"
	case errors.Is(err, ErrNotNotebook):
		return "not_notebook"
	case errors.Is(err, ErrNotSheet):
		return "not_sheet"
	case errors.Is(err, ErrDocumentNotFound):
		return "document_not_found"
	case errors.Is(err, store.ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrInvalid):
		return "invalid"
	}
	return ""
}

// GetDraft returns the current mutable Draft pointer. A document has none.
func (s *Service) GetDraft(ctx context.Context, flat string) (store.Draft, error) {
	f, err := s.st.GetFlat(ctx, flat)
	if err != nil {
		return store.Draft{}, err
	}
	if err := s.refuseUnversioned(ctx, f); err != nil {
		return store.Draft{}, err
	}
	return s.st.GetDraft(ctx, flat)
}

// CreateVersion requests saving the current draft revision as a new numbered version;
// zero selects the current draft revision.
func (s *Service) CreateVersion(ctx context.Context, flat string, revision int, hash string, via Via) (ActionResult, error) {
	unlock, err := s.lockStorageCtx(ctx, flat)
	if err != nil {
		return ActionResult{}, err
	}
	defer unlock()
	f, err := s.st.GetFlat(ctx, flat)
	if err != nil {
		return ActionResult{}, err
	}
	if err := s.refuseUnversioned(ctx, f); err != nil {
		return ActionResult{}, err
	}
	if err := s.checkVersionQuota(ctx, f); err != nil {
		return ActionResult{}, err
	}
	d, err := s.st.GetDraft(ctx, flat)
	if err != nil {
		return ActionResult{}, err
	}
	if revision != 0 && revision != d.Revision {
		return ActionResult{}, fmt.Errorf("%w: %w: draft revision changed", ErrConflict, ErrStaleApproval)
	}
	if hash != "" && hash != d.Hash {
		return ActionResult{}, fmt.Errorf("%w: %w: draft hash changed", ErrConflict, ErrStaleApproval)
	}
	rev, err := s.st.GetDraftRevision(ctx, flat, d.Revision)
	if err != nil {
		return ActionResult{}, err
	}
	if rev.Pruned {
		return ActionResult{}, fmt.Errorf("%w: draft revision %d was pruned", ErrConflict, rev.Revision)
	}
	if err := s.checkCandidateType(ctx, f, d.Manifest, fmt.Sprintf("draft revision %d", d.Revision)); err != nil {
		return ActionResult{}, err
	}
	latest, _, err := s.latestVersion(ctx, flat)
	if err != nil {
		return ActionResult{}, err
	}
	key, err := s.providerKey(ctx, flat)
	if err != nil {
		return ActionResult{}, err
	}
	return s.requestFrozen(ctx, flat, "create_version", publishParams{Revision: d.Revision, Hash: d.Hash, BaseVersion: latest.Number, ExpectedLive: f.LiveVersion, Visibility: string(f.Visibility.Canonical()), Providers: key, SignInSeq: &f.SignInSeq}, via, "")
}

// SaveDraft is the explicit Draft save facade with optimistic revision checking.
func (s *Service) SaveDraft(ctx context.Context, flat string, files []bundle.File, meta SaveMeta, expectedRevision int, via Via) (store.Version, error) {
	meta.CheckRevision = true
	meta.ExpectedRevision = expectedRevision
	return s.SaveVersion(ctx, flat, files, meta, via)
}

// RequestPublish is the pending-action facade used by transports.
func (s *Service) RequestPublish(ctx context.Context, flat string, revision int, hash string, via Via) (ActionResult, error) {
	return s.Publish(ctx, flat, revision, hash, via)
}

var ErrUnchangedContent = errors.New("content already published")

func snapshotHash(path string) (string, error) {
	h := sha256.New()
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h.Write(b)
	err = filepath.Walk(path+".data", func(p string, info os.FileInfo, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			rel, _ := filepath.Rel(path+".data", p)
			h.Write([]byte(rel))
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h.Write(b)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Service) stopPreviewExposure(ctx context.Context, host string) error {
	var err error
	if n, ok := s.cfg.Lifecycle.(LifecyclePreviewNet); ok {
		err = n.StopExposure(ctx, host)
	} else {
		err = s.cfg.Private.Stop(host)
	}
	if err == nil {
		s.revokeRoute("preview:" + host)
	}
	return err
}

// stopSlugRoutes is the destructive teardown used by delete and redirect
// expiry. A lifecycle manager may own a provider identity even when the only
// registered route is Funnel, so its slug-wide operation is authoritative.
func (s *Service) stopSlugRoutes(ctx context.Context, slugName string) error {
	if n, ok := s.cfg.Lifecycle.(LifecycleSlugNet); ok {
		if err := n.StopSlug(ctx, slugName); err != nil {
			return fmt.Errorf("%w: retire routes for %s: %w", ErrConflict, slugName, err)
		}
		s.revokeRoute("public:" + slugName)
		return nil
	}
	if err := s.stopPublicRoutes(ctx, slugName); err != nil {
		return err
	}
	if err := s.stopPreviewExposure(ctx, slugName); err != nil {
		return fmt.Errorf("stop private routes: %w", err)
	}
	return nil
}
func (s *Service) verifyContent(flat string, v store.Version) error {
	files, err := bundle.FromDir(s.contentDir(flat, v), bundle.Limits{MaxBytes: max(v.Size+1, s.UploadLimit())})
	if err != nil {
		return err
	}
	if bundle.Hash(files) != v.Hash {
		return fmt.Errorf("%w: %w: immutable content hash changed", ErrConflict, ErrStaleApproval)
	}
	return nil
}

// restorePreviews retains persisted Private targets and their isolated data.
func (s *Service) restorePreviews(ctx context.Context) {
	ps, err := s.st.ListPreviews(ctx, "")
	if err != nil {
		s.logf("restore previews: %v", err)
		return
	}
	for _, p := range ps {
		if !p.LastAccess.Add(s.previewTTL()).After(s.now()) {
			_ = s.st.DeletePreview(ctx, p.Host)
			continue
		}
		var v store.Version
		if p.Target == "draft" {
			r, e := s.st.GetDraftRevision(ctx, p.Flat, p.Revision)
			err = e
			v = versionFromRevision(r)
		} else {
			v, err = s.st.GetVersion(ctx, p.Flat, p.Version)
		}
		if err != nil || v.Pruned {
			s.Event(ctx, p.Flat, "error", "preview", "preview target unavailable after restart", nil)
			continue
		}
		data := filepath.Join(s.flatDir(p.Flat), "previews", p.Host)
		built, err := s.build(ctx, p.Flat, v, data, s.state(p.Flat).previewSink())
		if err != nil {
			s.Event(ctx, p.Flat, "error", "preview", err.Error(), nil)
			continue
		}
		prev := &preview{host: p.Host, flat: p.Flat, version: p.Version, handler: built.handler, inst: built.inst, dataDir: data}
		prev.last.Store(p.LastAccess.UnixMilli())
		handler := s.previewHandler(prev)
		if _, err := s.servePreview(ctx, p.Flat, p.Host, handler); err != nil {
			if built.inst != nil {
				built.inst.Stop()
			}
			s.Event(ctx, p.Flat, "error", "preview", err.Error(), nil)
			continue
		}
		s.mu.Lock()
		s.prevs[p.Host] = prev
		s.mu.Unlock()
	}
}

// revokeProviderRoutes narrows only Private Tailscale, NetBird and reverse
// proxy access. Public routes still require the approved Public-to-Private
// transition before revocation.
func (s *Service) revokeProviderRoutes(ctx context.Context, slug string, id ProviderID) error {
	if !PrivateRouteProvider(id) {
		return s.providerNotInUse(ctx, slug, id)
	}
	stopper, ok := s.cfg.Lifecycle.(LifecycleProviderStopper)
	if !ok {
		return s.providerNotInUse(ctx, slug, id)
	}
	names := []string{slug}
	s.mu.Lock()
	for old, r := range s.redir {
		if r.cur == slug {
			names = append(names, old)
		}
	}
	s.mu.Unlock()
	for _, name := range names {
		if err := stopper.StopProviderRoutes(ctx, name, id); err != nil {
			return fmt.Errorf("%w: cannot confirm %s routes are stopped: %w", ErrProviderInUse, id, err)
		}
	}
	return s.providerNotInUse(ctx, slug, id)
}

// providerNotInUse refuses revocation without altering either the persisted
// opt-in or a route. Include preview hosts and rename aliases in this check.
func (s *Service) providerNotInUse(ctx context.Context, slug string, id ProviderID) error {
	names := []string{slug}
	s.mu.Lock()
	for old, r := range s.redir {
		if r.cur == slug {
			names = append(names, old)
		}
	}
	s.mu.Unlock()
	if inspector, ok := s.cfg.Lifecycle.(LifecycleRouteInspector); ok {
		for _, name := range names {
			active, err := inspector.HasProviderRoute(ctx, name, id)
			if err != nil {
				return fmt.Errorf("%w: cannot confirm %s routes are stopped: %v", ErrProviderInUse, id, err)
			}
			if active {
				return fmt.Errorf("%w: %s on %s; stop this provider's routes before revoking permission", ErrProviderInUse, id, name)
			}
		}
		return nil
	}
	if observer, ok := s.cfg.Lifecycle.(LifecycleObserver); ok {
		for _, name := range names {
			res, err := observer.ExposureStatus(ctx, name)
			if err != nil {
				return fmt.Errorf("%w: cannot inspect %s: %v", ErrProviderInUse, id, err)
			}
			for _, ep := range res.Endpoints {
				if ep.Provider == id && (ep.Ready || ep.State == "starting" || ep.State == "needs-login" || ep.State == "error") {
					return fmt.Errorf("%w: %s on %s", ErrProviderInUse, id, name)
				}
			}
		}
		return nil
	}
	// An adapter without route inspection cannot prove a running provider idle.
	lf := s.state(slug)
	// Funnel is left out here, as it always was.
	publicIDs := []ProviderID{ProviderPortal, ProviderZrok, ProviderCloudflareQuick, ProviderNetbirdExpose, ProviderProxyPublic}
	if (slices.Contains(publicIDs, id) && lf.publicServed) || (PrivateRouteProvider(id) && lf.privateServed) || s.cfg.Lifecycle != nil {
		return fmt.Errorf("%w: cannot confirm %s routes are stopped", ErrProviderInUse, id)
	}
	return nil
}

// RequestCreateVersion records a frozen version creation approval.
func (s *Service) RequestCreateVersion(ctx context.Context, flat string, revision int, hash string, via Via) (ActionResult, error) {
	return s.CreateVersion(ctx, flat, revision, hash, via)
}

// Publish is retained internally for existing core callers and pending approvals.
func (s *Service) Publish(ctx context.Context, flat string, revision int, hash string, via Via) (ActionResult, error) {
	return s.CreateVersion(ctx, flat, revision, hash, via)
}
