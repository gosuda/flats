package core

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/flats/internal/store"
	"github.com/gosuda/flats/internal/webhook"
)

// Operator key ids (store.HostKey.ID).
const (
	HostKeyTailscale = "tailscale"
	HostKeyZrok      = "zrok"
	HostKeyNetbird   = "netbird"

	// The two keys of the event webhook (docs/spec/event-webhook.md, rule 6). Only `flats key` sets them.
	HostKeyWebhookURL    = "webhook-url"
	HostKeyWebhookSecret = "webhook-secret"

	// The client secret of console sign-in (docs/spec/built-in-auth.md, rule 15). `flats key ls` lists it, and only
	// `flats auth oidc secret set` and `rm` change it, so that every stored value has a binding.
	HostKeyConsoleOIDC = store.ConsoleOIDCKeyID
)

// ProviderKeyIDs lists the keys of the network providers in display order. The console shows and sets these.
var ProviderKeyIDs = []string{HostKeyTailscale, HostKeyNetbird, HostKeyZrok}

// HostKeyIDs lists every operator key that `flats key` accepts: the provider keys and the two webhook keys.
var HostKeyIDs = slices.Concat(ProviderKeyIDs, []string{HostKeyWebhookURL, HostKeyWebhookSecret})

// Where a stored key came from (store.HostKey.Source).
const (
	KeySourceConsole = "console"
	KeySourceCLI     = "cli"
	KeySourceFlag    = "flag"
	KeySourceEnv     = "env"
	KeySourceConfig  = "config"
)

// maxHostKeyLen bounds a key value; real keys are far shorter.
const maxHostKeyLen = 4096

// CheckHostKeyValue checks a key value before it is stored or used. A
// Tailscale key must be an auth key: OAuth client secrets and API keys are
// refused. Whether it is reusable cannot be told from the key.
func CheckHostKeyValue(id, v string) error {
	switch {
	case v == "":
		return invalidf("the %s key is empty", id)
	case len(v) > maxHostKeyLen:
		return invalidf("the %s key is longer than %d bytes", id, maxHostKeyLen)
	case strings.ContainsAny(v, " \t\r\n"):
		return invalidf("the %s key contains white space", id)
	}
	switch id {
	case HostKeyWebhookURL:
		if err := webhook.CheckURL(v); err != nil {
			return invalidf("the webhook URL is refused: %v", err)
		}
		return nil
	case HostKeyWebhookSecret:
		if err := webhook.CheckSecret(v); err != nil {
			return invalidf("the webhook secret is refused: %v", err)
		}
		return nil
	}
	if id == HostKeyNetbird {
		if !setupKeyRE.MatchString(v) {
			return invalidf("a NetBird setup key is a UUID such as 8f3c2a1e-4b5d-4c6e-9f70-0123456789ab; copy it from Setup Keys in the NetBird dashboard")
		}
		return nil
	}
	if id != HostKeyTailscale {
		return nil
	}
	switch {
	case strings.HasPrefix(v, "tskey-auth-"):
		return nil
	case strings.HasPrefix(v, "tskey-client-"):
		return invalidf("this is a Tailscale OAuth client secret; create a reusable auth key under Settings > Keys in the Tailscale admin console instead")
	case strings.HasPrefix(v, "tskey-api-"):
		return invalidf("this is a Tailscale API access token; create a reusable auth key under Settings > Keys in the Tailscale admin console instead")
	default:
		return invalidf("a Tailscale auth key starts with tskey-auth-; create a reusable auth key under Settings > Keys in the Tailscale admin console")
	}
}

// setupKeyRE matches a NetBird setup key, which NetBird parses as a UUID.
var setupKeyRE = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)

func hostKeyAAD(id string) []byte { return []byte("host-key\x00" + id) }

func hostKeyAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SealHostKey encrypts value for id under the host key, creating the key file when there is none
// yet. A configured key is never created. The record carries the key ID of the key that sealed it.
func SealHostKey(keyFile KeyFile, id, value string, source string, now time.Time) (store.HostKey, error) {
	key, err := keyFile.LoadOrCreate()
	if err != nil {
		return store.HostKey{}, err
	}
	g, err := hostKeyAEAD(key)
	if err != nil {
		return store.HostKey{}, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return store.HostKey{}, err
	}
	return store.HostKey{ID: id, Nonce: nonce, Ciphertext: g.Seal(nil, nonce, []byte(value), hostKeyAAD(id)),
		KeyID: KeyID(key), Source: source, UpdatedAt: now}, nil
}

// OpenHostKey decrypts a stored key value. It always tries the key: the key ID of the record is a label, and it only
// adds to the error of a value that did not open.
func OpenHostKey(keyFile KeyFile, k store.HostKey) (string, error) {
	if !k.HasValue() {
		return "", errors.New("the key record holds no value")
	}
	key, err := keyFile.Read()
	if err != nil {
		return "", err
	}
	g, err := hostKeyAEAD(key)
	if err != nil {
		return "", err
	}
	pt, err := g.Open(nil, k.Nonce, k.Ciphertext, hostKeyAAD(k.ID))
	if err != nil {
		return "", fmt.Errorf("decrypt the stored %s key: %w%s; the key at %s does not match flats.db: put back the matching key, which `flats secret restore-key` restores from its recovery copy, or remove this key with `flats key rm` while the host is stopped and register it again", k.ID, err, sealedByAnotherKey(k.KeyID, KeyID(key)), keyFile.Path())
	}
	return string(pt), nil
}

// StoredHostKey returns the value stored for id, or "" with no stored value.
func StoredHostKey(ctx context.Context, keyFile KeyFile, st *store.Store, id string) (string, store.HostKey, error) {
	k, err := st.GetHostKey(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return "", store.HostKey{}, nil
	}
	if err != nil {
		return "", store.HostKey{}, err
	}
	if !k.HasValue() {
		return "", k, nil
	}
	v, err := OpenHostKey(keyFile, k)
	return v, k, err
}

// PutHostKeyValue seals and stores value for id, and writes the key.set audit event of audit in the same transaction.
func PutHostKeyValue(ctx context.Context, keyFile KeyFile, st *store.Store, id, value, source string, now time.Time, audit store.Audit) error {
	k, err := SealHostKey(keyFile, id, value, source, now)
	if err != nil {
		return err
	}
	return st.PutHostKey(ctx, k, audit)
}

// SameKey compares two key values in constant time.
func SameKey(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
