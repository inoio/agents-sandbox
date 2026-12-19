package agenttest

import (
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

func TestIsOpencode2DaemonHealthRequestComparesEveryField(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	provider, ok := agent.AsDaemonProvider(a)
	if !ok {
		t.Fatal("opencode2 does not implement DaemonProvider")
	}
	req := provider.DaemonHealthRequest()
	if !IsOpencode2DaemonHealthRequest(req) {
		t.Fatal("IsOpencode2DaemonHealthRequest(provider request) = false, want true")
	}
	for name, mutate := range map[string]func(*guest.HTTPRequest){
		"method":         func(r *guest.HTTPRequest) { r.Method = "POST" },
		"url":            func(r *guest.HTTPRequest) { r.URL = "http://127.0.0.1:4096/api/other" },
		"header":         func(r *guest.HTTPRequest) { r.Header = nil },
		"timeout":        func(r *guest.HTTPRequest) { r.Timeout += time.Second },
		"fail on status": func(r *guest.HTTPRequest) { r.FailOnStatus = true },
		"include":        func(r *guest.HTTPRequest) { r.Include = true },
		"body present":   func(r *guest.HTTPRequest) { r.Body = []byte("{}") },
	} {
		t.Run(name, func(t *testing.T) {
			mutated := provider.DaemonHealthRequest()
			mutate(&mutated)
			if IsOpencode2DaemonHealthRequest(mutated) {
				t.Errorf("IsOpencode2DaemonHealthRequest(mutated %s) = true, want false", name)
			}
		})
	}
}

type opencode2StubAgent struct{}

func (opencode2StubAgent) Name() string               { return "opencode2" }
func (opencode2StubAgent) ConfigDirName() string      { return "opencode" }
func (opencode2StubAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }
func (opencode2StubAgent) Experimental() bool         { return false }

func TestIsOpencode2DaemonHealthRequestReturnsFalseWithoutDaemonProvider(t *testing.T) {
	original, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	t.Cleanup(func() { agent.Register(original) })
	agent.Register(opencode2StubAgent{})

	if IsOpencode2DaemonHealthRequest(guest.HTTPRequest{}) {
		t.Fatal("IsOpencode2DaemonHealthRequest = true for a profile without DaemonProvider, want false")
	}
}
