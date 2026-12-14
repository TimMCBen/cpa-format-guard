// Package guard rejects model requests by client protocol, upstream protocol and model.
//
// Rules are evaluated in order and the first match wins. A typical use is forcing
// clients to call a model through its native API, for example Claude only via
// /v1/messages, because cross-format translation can change request semantics.
package guard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const (
	PluginName = "format-guard"
	Version    = "0.2.0"
)

const (
	ActionDeny  = "deny"
	ActionAllow = "allow"

	defaultMessage = "This model is not available through this API format on this service."
	defaultCode    = "request_format_not_allowed"
)

// Rule matches a request when every non-empty field matches. Empty lists match anything.
type Rule struct {
	// Name labels the rule in configuration and error messages.
	Name string `yaml:"name"`
	// SourceFormats are client protocols: openai (Chat Completions), openai-response
	// (Responses), claude (Messages), gemini, codex, ...
	SourceFormats []string `yaml:"source_formats"`
	// ToFormats are upstream protocols chosen after credential selection, using the same names.
	ToFormats []string `yaml:"to_formats"`
	// Models are glob patterns matched against the requested and the selected model.
	// Provider prefixes such as "vendor/" are ignored.
	Models []string `yaml:"models"`
	// Stream limits the rule to streaming (true) or non-streaming (false) requests.
	Stream *bool `yaml:"stream"`
	// Action is deny (default) or allow. Allow rules exempt requests from later rules.
	Action string `yaml:"action"`
	// StatusCode is the HTTP status for deny (4xx only, default 400).
	StatusCode int `yaml:"status_code"`
	// Message and Code are returned in an OpenAI-style error envelope.
	Message string `yaml:"message"`
	Code    string `yaml:"code"`
}

// Config is unmarshaled from plugins.configs.format-guard.
type Config struct {
	Rules []Rule `yaml:"rules"`
}

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type registration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  capabilities       `json:"capabilities"`
}

type capabilities struct {
	RequestInterceptor               bool `json:"request_interceptor"`
	RequestInterceptorOmitBodyBefore bool `json:"request_interceptor_omit_body_before,omitempty"`
	RequestInterceptorOmitBodyAfter  bool `json:"request_interceptor_omit_body_after,omitempty"`
}

// Runtime holds the active configuration.
type Runtime struct {
	mu  sync.RWMutex
	cfg Config
}

// New returns a Runtime with no rules, which allows every request.
func New() *Runtime {
	return &Runtime{}
}

// Configure parses YAML config, validates rules and fills defaults.
func (r *Runtime) Configure(raw []byte) error {
	var cfg Config
	if len(raw) > 0 {
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("parse %s config: %w", PluginName, err)
		}
	}
	for i := range cfg.Rules {
		rule := &cfg.Rules[i]
		rule.Action = strings.ToLower(strings.TrimSpace(rule.Action))
		switch rule.Action {
		case "":
			rule.Action = ActionDeny
		case ActionDeny, ActionAllow:
		default:
			return fmt.Errorf("%s rule %d (%s): unknown action %q", PluginName, i+1, rule.Name, rule.Action)
		}
		if rule.StatusCode < 400 || rule.StatusCode > 499 {
			rule.StatusCode = http.StatusBadRequest
		}
		if strings.TrimSpace(rule.Message) == "" {
			rule.Message = defaultMessage
		}
		if strings.TrimSpace(rule.Code) == "" {
			rule.Code = defaultCode
		}
	}
	r.mu.Lock()
	r.cfg = cfg
	r.mu.Unlock()
	return nil
}

func (r *Runtime) config() Config {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg
}

// HandleMethod dispatches one plugin ABI call.
func (r *Runtime) HandleMethod(method string, request []byte) []byte {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req lifecycleRequest
		if len(request) > 0 {
			_ = json.Unmarshal(request, &req)
		}
		if err := r.Configure(req.ConfigYAML); err != nil {
			return errorEnvelope("config_error", err.Error(), http.StatusInternalServerError)
		}
		return okEnvelope(registration{
			SchemaVersion: pluginabi.SchemaVersion,
			Metadata: pluginapi.Metadata{
				Name:    PluginName,
				Version: Version,
				Author:  "TimMCBen",
				// CPA rejects plugins whose metadata omits a repository URL.
				GitHubRepository: "https://github.com/TimMCBen/cpa-format-guard",
				ConfigFields: []pluginapi.ConfigField{
					{Name: "rules", Type: pluginapi.ConfigFieldTypeString, Description: "Ordered rules, first match wins; no rules allows everything. See README."},
				},
			},
			Capabilities: capabilities{
				RequestInterceptor:               true,
				RequestInterceptorOmitBodyBefore: true,
				RequestInterceptorOmitBodyAfter:  true,
			},
		})
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		return okEnvelope(map[string]any{})
	case pluginabi.MethodRequestInterceptBefore:
		// ToFormat is only known after credential selection.
		return okEnvelope(pluginapi.RequestInterceptResponse{})
	case pluginabi.MethodRequestInterceptAfter:
		var req pluginapi.RequestInterceptRequest
		if err := json.Unmarshal(request, &req); err != nil {
			// Never block traffic because of a decoding problem.
			return okEnvelope(pluginapi.RequestInterceptResponse{})
		}
		return okEnvelope(r.Decide(req))
	default:
		return errorEnvelope(pluginabi.ErrorCodeNotImplemented, "unsupported method: "+method, http.StatusNotImplemented)
	}
}

// Decide applies the first matching rule.
func (r *Runtime) Decide(req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	for _, rule := range r.config().Rules {
		if !rule.matches(req) {
			continue
		}
		if rule.Action == ActionAllow {
			return pluginapi.RequestInterceptResponse{}
		}
		body, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": rule.Message,
				"type":    "invalid_request_error",
				"code":    rule.Code,
			},
		})
		return pluginapi.RequestInterceptResponse{
			Terminate:       true,
			StatusCode:      rule.StatusCode,
			ResponseHeaders: http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
			ResponseBody:    body,
		}
	}
	return pluginapi.RequestInterceptResponse{}
}

func (rule Rule) matches(req pluginapi.RequestInterceptRequest) bool {
	if rule.Stream != nil && *rule.Stream != req.Stream {
		return false
	}
	if len(rule.SourceFormats) > 0 && !matchExact(rule.SourceFormats, req.SourceFormat) {
		return false
	}
	if len(rule.ToFormats) > 0 && !matchExact(rule.ToFormats, req.ToFormat) {
		return false
	}
	if len(rule.Models) > 0 && !matchGlob(rule.Models, req.RequestedModel) && !matchGlob(rule.Models, req.Model) {
		return false
	}
	return true
}

func matchExact(values []string, value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, v := range values {
		if value != "" && strings.ToLower(strings.TrimSpace(v)) == value {
			return true
		}
	}
	return false
}

// matchGlob ignores any provider prefix such as "vendor/claude-x".
func matchGlob(patterns []string, model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if slash := strings.LastIndexByte(model, '/'); slash >= 0 {
		model = model[slash+1:]
	}
	if model == "" {
		return false
	}
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if ok, _ := path.Match(p, model); ok {
			return true
		}
	}
	return false
}

func okEnvelope(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return errorEnvelope("marshal_error", err.Error(), http.StatusInternalServerError)
	}
	out, _ := json.Marshal(pluginabi.Envelope{OK: true, Result: raw})
	return out
}

func errorEnvelope(code, message string, status int) []byte {
	out, _ := json.Marshal(pluginabi.Envelope{OK: false, Error: &pluginabi.Error{Code: code, Message: message, HTTPStatus: status}})
	return out
}
