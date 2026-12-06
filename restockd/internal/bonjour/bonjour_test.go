package bonjour

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSuffixed(t *testing.T) {
	long := strings.Repeat("a", 60) + "-bc"
	for _, c := range []struct {
		base string
		n    int
		want string
	}{
		{"restock", 0, "restock"},
		{"restock", 1, "restock"},
		{"restock", 2, "restock-2"},
		{"restock", 10, "restock-10"},
		{long, 1, long},
		{long, 2, strings.Repeat("a", 60) + "-2"},
		{strings.Repeat("a", 59) + "-xyz", 3, strings.Repeat("a", 59) + "-x-3"},
	} {
		got := Suffixed(c.base, c.n)
		if got != c.want || len(got) > 63 {
			t.Errorf("Suffixed(%q, %d) = %q, want %q", c.base, c.n, got, c.want)
		}
	}
}

func TestNotifierOrder(t *testing.T) {
	var mu sync.Mutex
	var got []Status
	release := make(chan struct{})
	n := notifier{fn: func(s Status) {
		<-release
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
	}}
	n.set(Status{Name: "a.local"})
	n.set(Status{Name: "a.local"})
	n.set(Status{Name: "b.local"})
	n.set(Status{Name: "c.local", Registered: true})
	if n.get() != (Status{Name: "c.local", Registered: true}) {
		t.Fatalf("get: %+v", n.get())
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		last := len(got) > 0 && got[len(got)-1] == n.get()
		mu.Unlock()
		if last || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 || len(got) > 2 || got[len(got)-1].Name != "c.local" {
		t.Fatalf("notifications: %+v", got)
	}
}
