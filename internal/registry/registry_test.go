package registry

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "workers.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	for _, id := range []string{"b", "a"} {
		w := Worker{ID: id, Terminal: "t-" + id}
		if err := s.Update(func(m map[string]Worker) error { m[id] = w; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := s.List()
	if err != nil || len(ws) != 2 || ws[0].ID != "a" {
		t.Fatalf("list = %+v, %v", ws, err)
	}
	w, err := s.Get("b")
	if err != nil || w.Terminal != "t-b" {
		t.Fatalf("get = %+v, %v", w, err)
	}
	if _, ok := w.LastTask(); ok {
		t.Fatal("no tasks yet")
	}
	st, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("file mode = %v, %v", st.Mode(), err)
	}
	// A failing update changes nothing.
	boom := errors.New("boom")
	if err := s.Update(func(m map[string]Worker) error { delete(m, "a"); return boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := s.Get("a"); err != nil {
		t.Fatal("a should survive a failed update")
	}
}

func TestStoreConcurrent(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "w.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(m map[string]Worker) error { m["x"] = Worker{ID: "x"}; return nil }); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.Update(func(m map[string]Worker) error {
				w := m["x"]
				w.Tasks = append(w.Tasks, Task{ID: len(w.Tasks) + 1})
				m["x"] = w
				return nil
			})
		}()
	}
	wg.Wait()
	w, _ := s.Get("x")
	if len(w.Tasks) != 20 {
		t.Fatalf("tasks = %d, want 20 (lost updates)", len(w.Tasks))
	}
	if last, _ := w.LastTask(); last.ID != 20 {
		t.Fatalf("last = %d", last.ID)
	}
}

func TestCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := Open(path)
	if _, err := s.List(); err == nil {
		t.Fatal("want an error for a corrupt registry")
	}
}

func TestDefaultPath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/x/state")
	p, err := DefaultPath()
	if err != nil || filepath.ToSlash(p) != "/x/state/claude-delegate/workers.json" {
		t.Fatalf("%q %v", p, err)
	}
}

func TestDefaultPathOverride(t *testing.T) {
	t.Setenv("DELEGATE_STATE_DIR", "/x/delegate")
	p, err := DefaultPath()
	if err != nil || filepath.ToSlash(p) != "/x/delegate/workers.json" {
		t.Fatalf("%q %v", p, err)
	}
}
