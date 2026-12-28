package main

import (
	"bytes"
	"cmp"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// Only the YAML file defines providers. Routes persist an alias, never a URL or key.
type configFile struct {
	Default   string              `yaml:"default"`
	Providers map[string]provider `yaml:"providers"`
}
type provider struct {
	Endpoint string               `yaml:"base_url"`
	KeyEnv   string               `yaml:"api_key_env"`
	Models   map[string]modelSpec `yaml:"models"`
}
type modelSpec struct {
	Profile profile `yaml:",inline"`
	Tools   *bool   `yaml:"tools,omitempty"`
	Window  *int    `yaml:"context,omitempty"`
	Output  *int    `yaml:"max_output,omitempty"`
	Workers *int    `yaml:"workers,omitempty"`
}
type profile struct {
	transientKey                      string
	RequestPath                       string  `yaml:"request_path,omitempty"`
	EffortField                       string  `yaml:"effort_field,omitempty"`
	OutputField                       string  `yaml:"output_field,omitempty"`
	ResponseBytes                     int64   `yaml:"response_bytes,omitempty"`
	Alias, Endpoint, KeyEnv, Provider string  `yaml:"-"`
	Window, Output, Workers           int     `yaml:"-"`
	Tools                             bool    `yaml:"-"`
	Model                             string  `yaml:"model"`
	ThinkingAPI                       string  `yaml:"thinking_api,omitempty"`
	Think                             string  `yaml:"thinking,omitempty"`
	Vision                            bool    `yaml:"vision,omitempty"`
	AudioInput                        bool    `yaml:"audio_input,omitempty"`
	VideoInput                        bool    `yaml:"video_input,omitempty"`
	FileInput                         bool    `yaml:"file_input,omitempty"`
	TaskSeconds                       int     `yaml:"task_seconds,omitempty"`
	RequestSeconds                    int     `yaml:"request_seconds,omitempty"`
	PageChars                         int     `yaml:"page_chars,omitempty"`
	CaptureBytes                      int     `yaml:"capture_bytes,omitempty"`
	WebBytes                          int     `yaml:"web_bytes,omitempty"`
	Calls                             int     `yaml:"calls,omitempty"`
	Tokens                            int     `yaml:"tokens,omitempty"`
	InputPrice                        float64 `yaml:"input_price,omitempty"`
	OutputPrice                       float64 `yaml:"output_price,omitempty"`
	Stream                            bool    `yaml:"stream,omitempty"`
}
type config struct {
	Default string
	Models  map[string]profile
}

type configError string

func (e configError) Error() string { return "config.yaml: " + string(e) }

func loadConfig(path string) config {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return config{}
	}
	must(err)
	c, err := parseConfig(b)
	must(err)
	return c
}

var requestPath = regexp.MustCompile(`^(/[a-zA-Z0-9_~-][a-zA-Z0-9_.:~-]*)+/?$`)

func validParam(key string) bool {
	switch key {
	case "model", "messages", "tools", "stream", "stream_options":
		return false
	}
	return envName.MatchString(key)
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validName(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}
func validEndpoint(s string) bool {
	u, e := url.Parse(s)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(s, "?#") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
}

func parseConfig(b []byte) (config, error) {
	var f configFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if dec.Decode(&f) != nil || dec.Decode(new(any)) != io.EOF || len(f.Providers) == 0 {
		return config{}, configError("请使用单份 default + providers YAML，检查字段名和重复项；不支持旧配置。")
	}
	c := config{Default: f.Default, Models: make(map[string]profile)}
	for name, v := range f.Providers {
		if !validName(name) || !validEndpoint(v.Endpoint) || !envName.MatchString(v.KeyEnv) || len(v.Models) == 0 {
			return config{}, configError("供应商需要名称、HTTPS base_url、api_key_env 变量名和 models。")
		}
		for alias, s := range v.Models {
			if _, exists := c.Models[alias]; exists || !validName(alias) || !validName(s.Profile.Model) {
				return config{}, configError("模型别名须全局唯一，别名和 model 均不能为空或含空白。")
			}
			p, err := s.resolve(alias, name, v)
			if err != nil {
				return config{}, err
			}
			c.Models[alias] = p
		}
	}
	if _, ok := c.Models[c.Default]; !ok {
		return config{}, configError("default 必须指向已配置的模型别名。")
	}
	return c, nil
}
func (s modelSpec) resolve(alias, providerName string, v provider) (profile, error) {
	p := s.Profile
	p.Alias, p.Endpoint, p.KeyEnv, p.Provider = alias, v.Endpoint, v.KeyEnv, providerName
	p.RequestPath = cmp.Or(p.RequestPath, "/chat/completions")
	p.EffortField = cmp.Or(p.EffortField, "reasoning_effort")
	p.OutputField = cmp.Or(p.OutputField, "max_tokens")
	p.ResponseBytes = cmp.Or(p.ResponseBytes, 64<<20)
	if !requestPath.MatchString(p.RequestPath) || !validParam(p.EffortField) || !validParam(p.OutputField) || p.OutputField == p.EffortField || p.ResponseBytes < 1 {
		return profile{}, configError("请检查模型请求路径、参数名和响应大小限制。")
	}
	p.Tools = s.Tools == nil || *s.Tools
	p.Window, p.Output, p.Workers = 256000, 64000, 3
	if s.Window != nil {
		p.Window = *s.Window
	}
	if s.Output != nil {
		p.Output = *s.Output
	}
	if s.Workers != nil {
		p.Workers = *s.Workers
	}
	p.RequestSeconds = cmp.Or(p.RequestSeconds, 120)
	p.PageChars = cmp.Or(p.PageChars, 4096)
	p.CaptureBytes = cmp.Or(p.CaptureBytes, 8<<20)
	p.WebBytes = cmp.Or(p.WebBytes, 8<<20)
	if p.Think != "" && p.Think != "off" && !slices.Contains(p.efforts(), p.Think) {
		return profile{}, configError("不支持该思考档位。")
	}
	const maxSeconds = int(math.MaxInt64 / int64(time.Second))
	if p.Output < 1 || p.Window <= p.Output || p.Workers < 1 || p.Calls < 0 || p.Tokens < 0 ||
		p.TaskSeconds < 0 || p.TaskSeconds > maxSeconds || p.RequestSeconds < 0 || p.RequestSeconds > maxSeconds ||
		p.PageChars < 0 || p.WebBytes < 0 || p.CaptureBytes < 0 {
		return profile{}, configError("请检查 context > max_output > 0、workers ≥ 1、预算和超时。")
	}
	if p.InputPrice < 0 || p.OutputPrice < 0 || math.IsNaN(p.InputPrice+p.OutputPrice) || math.IsInf(p.InputPrice+p.OutputPrice, 0) {
		return profile{}, configError("请检查模型单价。")
	}
	return p, nil
}
