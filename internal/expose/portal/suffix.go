package portal

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/gosuda/portal-tunnel/v2/portal/namespace"

	"github.com/gosuda/flats/internal/slug"
)

// The name suffix (docs/spec/portal-name-suffix.md). With Config.NameSuffix, a
// slug registers on Portal as <base name>-<suffix>, where the base name is the
// name of the identity as the SDK loaded it. The suffix is drawn once for the
// slug and kept in <Dir>/<slug>.suffix, so the name survives restarts. With the
// setting off the file is not read, written or deleted, so turning the setting
// on again gives the same name.

// nameSuffixHint is added to ConflictHint while the name suffix is off.
const nameSuffixHint = ", or turn on portal.name_suffix"

// drawSuffix draws the suffix of a slug. Tests pin it.
var drawSuffix = func() string { return slug.Random(slug.RandomLen) }

// writeSuffixFile stores a suffix file. Tests replace it to fail.
var writeSuffixFile = writeFileAtomic

func (n *Net) suffixPath(sl string) string {
	return filepath.Join(n.cfg.Dir, sl+".suffix")
}

// validSuffix reports whether s is slug.RandomLen characters of [a-z0-9].
func validSuffix(s string) bool {
	if len(s) != slug.RandomLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// portalName returns the name the slug sl registers under, for an identity whose
// base name is base. An empty base stays empty defensively and its suffix file
// is not touched; loadIdentity normally substitutes the slug for a file that
// stores no service name (rule 8).
func (n *Net) portalName(sl, base string) (string, error) {
	if !n.cfg.NameSuffix || base == "" {
		return base, nil
	}
	suffix, err := n.loadSuffix(sl)
	if err != nil {
		return "", err
	}
	name := base + "-" + suffix
	if _, err := namespace.NormalizeServiceName(name); err != nil {
		return "", fmt.Errorf("portal: %s: %q, the name with the suffix of portal.name_suffix, is not a Portal name: %w", sl, name, err)
	}
	return name, nil
}

// loadSuffix returns the stored suffix of the slug sl, or draws and stores one when
// there is no file. A file that cannot be used fails the open: a new suffix
// would change the public address without the operator seeing it (rule 12).
func (n *Net) loadSuffix(sl string) (string, error) {
	path := n.suffixPath(sl)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		suffix := drawSuffix()
		if err := writeSuffixFile(path, []byte(suffix+"\n")); err != nil {
			return "", fmt.Errorf("portal: %s: the suffix file %s cannot be written: %w; make the folder writable, then deploy again or restart", sl, path, err)
		}
		return suffix, nil
	}
	if err != nil {
		return "", fmt.Errorf("portal: %s: the suffix file %s cannot be read: %w; make it readable, or delete it to draw a new suffix, which changes the Portal address", sl, path, err)
	}
	suffix := strings.TrimSpace(string(b))
	if !validSuffix(suffix) {
		return "", fmt.Errorf("portal: %s: the suffix file %s does not hold %d characters of a-z and 0-9; delete it to draw a new suffix, which changes the Portal address", sl, path, slug.RandomLen)
	}
	return suffix, nil
}

// conflictHint is ConflictHint, plus the name suffix as a second fix while
// it is off (rule 20).
func (n *Net) conflictHint() string {
	if n.cfg.NameSuffix {
		return ConflictHint
	}
	return ConflictHint + nameSuffixHint
}
