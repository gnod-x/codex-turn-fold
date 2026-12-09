//go:build cgo

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestNegotiatedSchemaVersion(t *testing.T) {
	for host, want := range map[uint32]uint32{0: 1, 1: 1, 5: 5, pluginabi.SchemaVersion: pluginabi.SchemaVersion, pluginabi.SchemaVersion + 10: pluginabi.SchemaVersion} {
		if got := negotiatedSchemaVersion(host); got != want {
			t.Errorf("host=%d got=%d want=%d", host, got, want)
		}
	}
}

func TestABIMethodLifecycleAndInvalidReconfigureFallback(t *testing.T) {
	codexTurnFoldABIState.Lock()
	codexTurnFoldABIState.plugin = nil
	codexTurnFoldABIState.shuttingDown = false
	codexTurnFoldABIState.Unlock()
	register := func(method, config string) abiRegistration {
		raw, _ := json.Marshal(abiLifecycleRequest{ConfigYAML: []byte(config), SchemaVersion: 10})
		out, err := handleABIMethod(context.Background(), method, raw)
		if err != nil {
			t.Fatal(err)
		}
		var env abiEnvelope
		if json.Unmarshal(out, &env) != nil || !env.OK {
			t.Fatalf("bad envelope: %s", out)
		}
		var reg abiRegistration
		if json.Unmarshal(env.Result, &reg) != nil {
			t.Fatal("bad registration")
		}
		return reg
	}
	reg := register(pluginabi.MethodPluginRegister, "enabled: true\ntrigger_turns: 4\nchunk_turns: 2\n")
	if reg.Metadata.Name != pluginName || reg.Metadata.GitHubRepository == "" || !reg.Capabilities.RequestInterceptor {
		t.Fatalf("bad metadata: %+v", reg)
	}
	register(pluginabi.MethodPluginReconfigure, "trigger_turns: 1\n")
	codexTurnFoldABIState.RLock()
	p := codexTurnFoldABIState.plugin
	codexTurnFoldABIState.RUnlock()
	if p == nil || p.cfg.TriggerTurns != 4 {
		t.Fatalf("invalid reconfigure replaced valid config: %+v", p)
	}
	body := []byte(`{"model":"gpt-6.1-sol","input":[]}`)
	request, _ := json.Marshal(abiRequestInterceptRequest{RequestInterceptRequest: pluginapi.RequestInterceptRequest{Model: "gpt-6.1-sol", Body: body}})
	before, err := handleABIMethod(context.Background(), pluginabi.MethodRequestInterceptBefore, request)
	if err != nil {
		t.Fatal(err)
	}
	var beforeEnv abiEnvelope
	json.Unmarshal(before, &beforeEnv)
	var beforeResp pluginapi.RequestInterceptResponse
	json.Unmarshal(beforeEnv.Result, &beforeResp)
	if beforeResp.Body != nil {
		t.Fatal("empty input unexpectedly modified")
	}
	after, err := handleABIMethod(context.Background(), pluginabi.MethodRequestInterceptAfter, request)
	if err != nil {
		t.Fatal(err)
	}
	var afterEnv abiEnvelope
	json.Unmarshal(after, &afterEnv)
	var afterResp pluginapi.RequestInterceptResponse
	json.Unmarshal(afterEnv.Result, &afterResp)
	if afterResp.Body != nil {
		t.Fatal("after-auth must be no-op")
	}
	CodexTurnFoldPluginShutdown()
}

func TestABIRequestBodyBase64RoundTrip(t *testing.T) {
	cfg := testConfig()
	p := &codexTurnFoldPlugin{cfg: cfg}
	body := syntheticBody(80, "x")
	result, _ := p.InterceptRequestBeforeAuth(context.Background(), pluginapi.RequestInterceptRequest{Model: "gpt-6.1-sol", Body: body})
	if len(result.Body) == 0 {
		t.Fatal("expected folded body")
	}
	encoded := base64.StdEncoding.EncodeToString(result.Body)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || string(decoded) != string(result.Body) {
		t.Fatal("body encoding roundtrip failed")
	}
}

func TestABIModelDefaultsAndExplicitEmptyOverride(t *testing.T) {
	defer CodexTurnFoldPluginShutdown()
	for _, tc := range []struct {
		config string
		fold   bool
	}{
		{config: "trigger_turns: 4\nchunk_turns: 2\n", fold: false},
		{config: "models: []\ntrigger_turns: 4\nchunk_turns: 2\n", fold: true},
	} {
		raw, err := json.Marshal(abiLifecycleRequest{ConfigYAML: []byte(tc.config), SchemaVersion: 6})
		if err != nil {
			t.Fatal(err)
		}
		out, err := handleABIMethod(context.Background(), pluginabi.MethodPluginRegister, raw)
		if err != nil {
			t.Fatal(err)
		}
		var env abiEnvelope
		if err := json.Unmarshal(out, &env); err != nil || !env.OK {
			t.Fatalf("registration failed: %s, %v", out, err)
		}
		var reg abiRegistration
		if err := json.Unmarshal(env.Result, &reg); err != nil {
			t.Fatal(err)
		}
		foundDefault := false
		for _, field := range reg.Metadata.ConfigFields {
			if field.Name == "models" {
				foundDefault = reflect.DeepEqual(field.Default, []any{"gpt-6.1-sol"})
			}
		}
		if !foundDefault {
			t.Fatal("ABI metadata must advertise the safe model default")
		}
		for _, requested := range []string{"gpt-6-luna", "codex-auto-review"} {
			raw, err = json.Marshal(abiRequestInterceptRequest{RequestInterceptRequest: pluginapi.RequestInterceptRequest{
				Model: "gpt-6-luna", RequestedModel: requested, Body: syntheticBody(4, "fixture"),
			}})
			if err != nil {
				t.Fatal(err)
			}
			out, err = handleABIMethod(context.Background(), pluginabi.MethodRequestInterceptBefore, raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(out, &env); err != nil || !env.OK {
				t.Fatalf("interceptor failed: %s, %v", out, err)
			}
			var resp pluginapi.RequestInterceptResponse
			if err := json.Unmarshal(env.Result, &resp); err != nil {
				t.Fatal(err)
			}
			wantFold := tc.fold && requested != "codex-auto-review"
			if (len(resp.Body) > 0) != wantFold {
				t.Fatalf("config=%q requested=%s folded=%v want=%v", tc.config, requested, len(resp.Body) > 0, wantFold)
			}
		}
	}
}
