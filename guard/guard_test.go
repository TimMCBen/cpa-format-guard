package guard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const claudeOnlyMessages = `
rules:
  - name: claude-native-only
    source_formats: [openai]
    to_formats: [claude]
    models: ["claude-*"]
    message: "use /v1/messages"
    code: claude_requires_messages_api
`

func register(t *testing.T, yamlConfig string) (*Runtime, pluginabi.Envelope) {
	t.Helper()
	r := New()
	payload, _ := json.Marshal(lifecycleRequest{ConfigYAML: []byte(yamlConfig), SchemaVersion: pluginabi.SchemaVersion})
	var env pluginabi.Envelope
	if err := json.Unmarshal(r.HandleMethod(pluginabi.MethodPluginRegister, payload), &env); err != nil {
		t.Fatal(err)
	}
	return r, env
}

func decide(t *testing.T, r *Runtime, req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	t.Helper()
	payload, _ := json.Marshal(req)
	var env pluginabi.Envelope
	if err := json.Unmarshal(r.HandleMethod(pluginabi.MethodRequestInterceptAfter, payload), &env); err != nil || !env.OK {
		t.Fatalf("intercept_after failed: %v", err)
	}
	var resp pluginapi.RequestInterceptResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestNoRulesAllowsEverything(t *testing.T) {
	r, env := register(t, "")
	if !env.OK {
		t.Fatal("empty config must register")
	}
	if resp := decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "openai", ToFormat: "claude", Model: "claude-opus-5-5"}); resp.Terminate {
		t.Fatal("no rules must allow")
	}
}

func TestClaudeNativeOnlyRule(t *testing.T) {
	r, _ := register(t, claudeOnlyMessages)
	resp := decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "openai", ToFormat: "claude", Model: "claude-opus-5-5"})
	if !resp.Terminate || resp.StatusCode != 400 || !strings.Contains(string(resp.ResponseBody), `"code":"claude_requires_messages_api"`) {
		t.Fatalf("want 400 claude_requires_messages_api, got %+v %s", resp, resp.ResponseBody)
	}
	for _, req := range []pluginapi.RequestInterceptRequest{
		{SourceFormat: "claude", ToFormat: "claude", Model: "claude-opus-5-5"},
		{SourceFormat: "openai", ToFormat: "claude", Model: "deepseek-v4-pro"},
		{SourceFormat: "openai", ToFormat: "openai", Model: "glm-5.3"},
		{SourceFormat: "openai-response", ToFormat: "claude", Model: "claude-opus-5-5"},
	} {
		if decide(t, r, req).Terminate {
			t.Fatalf("must pass: %+v", req)
		}
	}
}

func TestModelMatchUsesRequestedModelAndIgnoresPrefix(t *testing.T) {
	r, _ := register(t, claudeOnlyMessages)
	if !decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "openai", ToFormat: "claude", Model: "upstream-x", RequestedModel: "claude-sonnet-5-5"}).Terminate {
		t.Fatal("requested Claude model must be rejected")
	}
	if !decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "openai", ToFormat: "claude", Model: "vendor/claude-haiku-5-5"}).Terminate {
		t.Fatal("prefixed Claude model must be rejected")
	}
}

func TestFirstMatchWinsAndAllowExempts(t *testing.T) {
	r, _ := register(t, `
rules:
  - name: keep-haiku
    action: allow
    models: ["claude-haiku-*"]
  - name: no-chat-for-claude
    source_formats: [openai]
    models: ["claude-*"]
    status_code: 422
`)
	if decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "openai", ToFormat: "claude", Model: "claude-haiku-5-5"}).Terminate {
		t.Fatal("allow rule must exempt haiku")
	}
	resp := decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "openai", ToFormat: "claude", Model: "claude-opus-5-5"})
	if !resp.Terminate || resp.StatusCode != 422 || !strings.Contains(string(resp.ResponseBody), defaultCode) {
		t.Fatalf("want 422 with default code, got %+v %s", resp, resp.ResponseBody)
	}
}

func TestStreamFilter(t *testing.T) {
	r, _ := register(t, `
rules:
  - source_formats: [gemini]
    stream: true
`)
	if !decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "gemini", ToFormat: "gemini", Model: "gemini-3-pro", Stream: true}).Terminate {
		t.Fatal("streaming gemini must be rejected")
	}
	if decide(t, r, pluginapi.RequestInterceptRequest{SourceFormat: "gemini", ToFormat: "gemini", Model: "gemini-3-pro"}).Terminate {
		t.Fatal("non-streaming gemini must pass")
	}
}

func TestInvalidStatusFallsBackTo400(t *testing.T) {
	r, _ := register(t, "rules:\n  - models: [\"*\"]\n    status_code: 200\n")
	if resp := decide(t, r, pluginapi.RequestInterceptRequest{Model: "any"}); resp.StatusCode != 400 {
		t.Fatalf("want 400, got %d", resp.StatusCode)
	}
}

func TestUnknownActionFailsRegistration(t *testing.T) {
	if _, env := register(t, "rules:\n  - action: block\n"); env.OK {
		t.Fatal("unknown action must be rejected")
	}
}

func TestRegistrationMetadataAndCapabilities(t *testing.T) {
	_, env := register(t, claudeOnlyMessages)
	if !env.OK || !strings.Contains(string(env.Result), `"request_interceptor":true`) {
		t.Fatalf("missing interceptor capability: %s", env.Result)
	}
	var reg registration
	_ = json.Unmarshal(env.Result, &reg)
	md := reg.Metadata
	if md.Name == "" || md.Version == "" || md.Author == "" || md.GitHubRepository == "" {
		t.Fatalf("CPA requires name, version, author and repository: %+v", md)
	}
}

func TestBeforeAuthAndBadInputNeverBlock(t *testing.T) {
	r, _ := register(t, "rules:\n  - models: [\"*\"]\n")
	var env pluginabi.Envelope
	_ = json.Unmarshal(r.HandleMethod(pluginabi.MethodRequestInterceptBefore, []byte(`{"Model":"x"}`)), &env)
	if !env.OK || strings.Contains(string(env.Result), `"Terminate":true`) {
		t.Fatal("before-auth must pass")
	}
	_ = json.Unmarshal(r.HandleMethod(pluginabi.MethodRequestInterceptAfter, []byte(`not json`)), &env)
	if !env.OK || strings.Contains(string(env.Result), `"Terminate":true`) {
		t.Fatal("undecodable input must pass")
	}
}
