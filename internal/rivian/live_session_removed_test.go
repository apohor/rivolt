package rivian

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Rivian refuses getLiveSessionHistory and the Rivian app never sends it, so Rivolt no longer does either: no document,
// no operation name, no per-session fetch loop and its retry anywhere in the shipped code. Comments may still name it.
func TestGetLiveSessionHistoryIsGone(t *testing.T) {
	root := filepath.Join("..", "..")
	banned := []string{`"getLiveSessionHistory"`, `getLiveSessionHistory(`, `chargingSessionMetadataLoop`, `chargingSessionMetadataFetcher`}
	scanned := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "dist", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		scanned++
		for _, s := range banned {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s still contains %s", p, s)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 50 {
		t.Fatalf("scanned only %d Go files from %s: wrong root", scanned, root)
	}
	if PermitOp("getLiveSessionHistory") != "other" {
		t.Error("getLiveSessionHistory is still a permit operation label")
	}
}

// syncBuf is a bytes.Buffer safe for the logger goroutine and the test.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
