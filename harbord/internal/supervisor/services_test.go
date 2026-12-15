package supervisor

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/atiannicelli/snug-harbor/harbord/internal/apitest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

func TestServicesRegistry(t *testing.T) {
	s, cfg, _, _ := newTestSupervisor(t, Options{})
	cfg.GatewayPort = 18080
	ctx := context.Background()
	kiwix := s.Register(Info{ID: "kiwix", Title: "Library", Path: "/library", Port: 8701})
	s.Register(Info{ID: "ollama", Title: "Ollama", Port: 8702})
	s.SetBuiltin(Builtin{Info: Info{ID: "gateway", Title: "Gateway", Path: "/", Port: 8080}})

	contract := apitest.Admin(t)
	list := s.Services(ctx)
	var ids []string
	for _, svc := range list {
		ids = append(ids, svc.ID)
		if err := contract.ValidateValue("Service", svc); err != nil {
			t.Error(err)
		}
	}
	if want := []string{"gateway", "immich", "jellyfin", "kiwix", "kolibri", "ollama", "open-webui", "search"}; !slices.Equal(ids, want) {
		t.Fatalf("ids = %v", ids)
	}
	gw := list[0]
	if gw.Kind != "builtin" || gw.State != Running || *gw.Port != 8080 || gw.PID == nil || gw.StartedAt == nil {
		t.Errorf("gateway = %+v", gw)
	}
	if k := list[4]; k.State != Unavailable || *k.StateReason != reasonPhase2 || *k.Path != "/learn" {
		t.Errorf("kolibri = %+v", k)
	}

	conflict := func(err error) bool {
		var pe *problem.Error
		return errors.As(err, &pe) && pe.Status == http.StatusConflict && pe.Code == "service_not_controllable"
	}
	for _, id := range []string{"gateway", "search", "kolibri", "kiwix"} {
		if _, err := s.Stop(ctx, id); !conflict(err) {
			t.Errorf("stop %s: %v", id, err)
		}
		if _, err := s.Restart(ctx, id); !conflict(err) {
			t.Errorf("restart %s: %v", id, err)
		}
	}
	var pe *problem.Error
	if _, err := s.Start(ctx, "nope"); !errors.As(err, &pe) || pe.Status != http.StatusNotFound {
		t.Errorf("start unknown: %v", err)
	}
	if _, ok := s.Service(ctx, "nope"); ok || s.ServiceLogPath("nope") != "" {
		t.Error("unknown service found")
	}
	if got := s.ServiceLogPath("kiwix"); got != cfg.LogFile("kiwix") {
		t.Errorf("log path = %s", got)
	}

	kiwix.SetSpec(helperSpec("sleep", func(context.Context) error { return nil }), "")
	kiwix.Want(true, "")
	waitState(t, kiwix, Running)
	svc, err := s.Stop(ctx, "kiwix")
	if err != nil || (svc.State != Stopping && svc.State != Stopped) {
		t.Fatalf("stop = %+v, %v", svc, err)
	}
	waitState(t, kiwix, Stopped)
	if svc, err = s.Start(ctx, "kiwix"); err != nil {
		t.Fatal(err)
	}
	waitState(t, kiwix, Running)
	if got, ok := s.Service(ctx, "kiwix"); !ok || got.Kind != "supervised" || got.PID == nil {
		t.Errorf("service = %+v", got)
	}
	if err := contract.ValidateValue("Service", svc); err != nil {
		t.Error(err)
	}

	var verbs []string
	s.SetBuiltin(Builtin{
		Info: Info{ID: "immich", Title: "Photos", Port: 8706}, Kind: "container",
		Status:  func(context.Context) (string, string) { return Stopped, "Photos starts when the admin logs in" },
		Version: func() string { return "v3.4.2" },
		Serving: func() int { return 1 },
		Control: func(_ context.Context, verb string) error { verbs = append(verbs, verb); return nil },
	})
	for _, fn := range []func(context.Context, string) (*model.Service, error){s.Start, s.Stop, s.Restart} {
		got, err := fn(ctx, "immich")
		if err != nil {
			t.Fatal(err)
		}
		if got.Kind != "container" || got.PID != nil || *got.Version != "v3.4.2" || got.Serving != 1 || got.State != Stopped {
			t.Errorf("immich = %+v", got)
		}
		if err := contract.ValidateValue("Service", got); err != nil {
			t.Error(err)
		}
	}
	if !slices.Equal(verbs, []string{"start", "stop", "restart"}) {
		t.Errorf("verbs = %v", verbs)
	}
}
