package terminal

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolveConfinement(t *testing.T) {
	base := filepath.Clean("/srv/code")
	if runtime.GOOS == "windows" {
		base = `C:\srv\code`
	}

	// A leading slash is cleaned to a path inside base (base/etc), not an escape.
	ok := []string{"", ".", "proj", "proj/sub", "a/b/c", "/etc"}
	for _, rel := range ok {
		if _, err := resolve(base, rel); err != nil {
			t.Errorf("resolve(%q) unexpected error: %v", rel, err)
		}
	}

	bad := []string{"..", "../..", "../etc", "proj/../../etc"}
	for _, rel := range bad {
		if _, err := resolve(base, rel); err == nil {
			t.Errorf("resolve(%q) should have been rejected", rel)
		}
	}
}
