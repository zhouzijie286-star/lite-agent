package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

const sampleConfig = `default: primary
providers:
  direct:
    base_url: https://direct.invalid
    api_key_env: LITE_TEST_DIRECT
    models:
      primary:
        model: vendor-main
        thinking_api: compatible
  other:
    base_url: https://alt.invalid/v1
    api_key_env: LITE_TEST_ALT
    models:
      custom:
        model: vendor/flash
        context: 64000
        max_output: 10000
        workers: 2
        calls: 6
        tokens: 100000
        tools: false
        thinking: off
      fast:
        model: vendor/fast
`

func configDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir() + "/app"
	must(os.MkdirAll(dir, 0700))
	save(dir+"/config.yaml", []byte(sampleConfig))
	t.Setenv("LITE_TEST_DIRECT", "direct-test")
	t.Setenv("LITE_TEST_ALT", "other-test")
	return dir
}

func TestYAMLProviders(t *testing.T) {
	dir := configDir(t)
	a := open(dir)
	defer a.db.Close()
	if got := strings.Join(a.models(), ","); got != "primary,custom,fast" {
		t.Fatalf("expected default and aliases, got %q", got)
	}
	p := a.profile("local")
	check(t, p.Window == 256000 && p.Output == 64000 && p.Think == "" && p.Tools)
	if fast := a.cfg.Models["fast"]; fast.Window != 256000 || fast.Output != 64000 {
		t.Fatalf("default context/output = %d/%d, want 256000/64000", fast.Window, fast.Output)
	}
	check(t, strings.Contains(a.reply("local", "/model custom"), "现在用 custom · other"))
	p = a.profile("local")
	check(t, p.Window == 64000 && p.Output == 10000 && p.Workers == 2 && !p.Tools && p.Think == "off" && p.Calls == 6 && p.Tokens == 100000)
	check(t, strings.Contains(a.reply("local", "/about"), "alt.invalid"))
	check(t, strings.Contains(a.reply("phone", "/model"), "现在用 primary · direct"))
	var seen []string
	a.http.Transport = wire(func(r *http.Request) string {
		var body struct{ Model string }
		must(json.NewDecoder(r.Body).Decode(&body))
		seen = append(seen, r.URL.String()+" "+body.Model+" "+r.Header.Get("Authorization"))
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	check(t, a.reply("local", "hello") == "ok")
	j := a.newRun("local")
	defer j.cancel()
	check(t, j.child(assignment{Goal: "x", Model: "fast"}) == "ok")
	check(t, a.reply("phone", "hi") == "ok")
	check(t, strings.Join(seen, ";") == "https://alt.invalid/v1/chat/completions vendor/flash Bearer other-test;https://alt.invalid/v1/chat/completions vendor/fast Bearer other-test;https://direct.invalid/chat/completions vendor-main Bearer direct-test")
}
func TestNoLegacyModelConfig(t *testing.T) {
	dir := configDir(t)
	save(dir+"/profiles.json", []byte(`{"legacy":{"Window":64000,"Output":10000,"Workers":2}}`))
	a := open(dir)
	defer a.db.Close()
	a.put("profile:stale", `{"Endpoint":"https://old.invalid"}`)
	check(t, strings.Join(a.models(), ",") == "primary,custom,fast")
	check(t, a.profile("local").Endpoint == "https://direct.invalid")
}
func testConfig(t *testing.T, endpoint, model string) config {
	t.Helper()
	t.Setenv("LITE_TEST_MAIN", "memory-only")
	c, e := parseConfig([]byte("default: " + model + "\nproviders:\n  primary:\n    base_url: " + endpoint + "\n    api_key_env: LITE_TEST_MAIN\n    models:\n      " + model + ": {model: " + model + "}\n"))
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func TestConfigRejectsInvalid(t *testing.T) {
	for name, text := range map[string]string{
		"legacy":         `{"Endpoint":"https://old.invalid","Model":"old"}`,
		"blank":          "",
		"multiple":       sampleConfig + "---\n" + sampleConfig,
		"typo":           strings.Replace(sampleConfig, "context:", "contex:", 1),
		"missingDefault": strings.Replace(sampleConfig, "default: primary", "default: gone", 1),
		"duplicate":      strings.Replace(sampleConfig, "fast:", "primary:", 1),
		"sameProvider":   strings.Replace(sampleConfig, "fast:", "custom:", 1),
		"insecure":       strings.Replace(sampleConfig, "https://", "http://", 1),
		"keyInURL":       strings.Replace(sampleConfig, "alt.invalid", "sensitive@alt.invalid", 1),
		"modelOverride":  sampleConfig + "        api_key_env: OTHER\n",
		"noModel":        strings.Replace(sampleConfig, "model: vendor/fast", "{}", 1),
		"secret":         strings.Replace(sampleConfig, "api_key_env: LITE_TEST_ALT", "api_key: sensitive", 1),
		"badKeyName":     strings.Replace(sampleConfig, "LITE_TEST_ALT", "not-a-key-name", 1),
		"workers":        strings.Replace(sampleConfig, "workers: 2", "workers: 0", 1),
		"budget":         strings.Replace(sampleConfig, "64000", "10000", 1),
		"negative":       sampleConfig + "        page_chars: -1\n",
		"badPort":        strings.Replace(sampleConfig, "alt.invalid", "alt.invalid:65536", 1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig([]byte(text))
			if err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatal("expected sanitized configuration error")
			}
		})
	}
}

func TestAliasRestart(t *testing.T) {
	dir := configDir(t)
	a := open(dir)
	a.reply("local", "/model primary")
	a.reply("local", "/think max")
	a.reply("local", "/model nope")
	a.db.Close()
	a = open(dir)
	defer a.db.Close()
	check(t, a.profile("local").Model == "vendor-main" && a.profile("local").Think == "max" && a.profile("phone").Alias == "primary")
	check(t, a.namedProfile("local", "custom").Think == "off")
	j := a.newRun("local")
	defer j.cancel()
	check(t, j.child(assignment{Model: "missing"}) == "未配置该模型")
	check(t, j.redact("direct-test other-test") == "[已隐藏] [已隐藏]")
}
func TestRequestOptions(t *testing.T) {
	a := open(configDir(t))
	defer a.db.Close()
	text := strings.Replace(sampleConfig, "model: vendor-main", `model: vendor-main
        request_path: /generate
        effort_field: effort
        output_field: max_completion_tokens
        thinking: ultra`, 1)
	cfg, err := parseConfig([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = cfg
	a.http.Transport = wire(func(r *http.Request) string {
		var b obj
		must(json.NewDecoder(r.Body).Decode(&b))
		check(t, r.URL.String() == "https://direct.invalid/generate" && b["effort"] == "ultra" && b["max_completion_tokens"] == float64(64000) && b["max_tokens"] == nil && b["reasoning_effort"] == nil)
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	check(t, a.reply("local", "hi") == "ok")
	for _, bad := range []string{"//evil.invalid", "/../test", "/x?token=bad"} {
		_, err := parseConfig([]byte(strings.Replace(text, "/generate", bad, 1)))
		check(t, err != nil)
	}
}

func TestAgentSearchChange(t *testing.T) {
	a := fixture(t)
	j, ok := a.start("local", 0)
	check(t, ok)
	defer j.finish()
	check(t, strings.Contains(string(encode(j.schemas())), "set_search_engine"))
	var c call
	c.Function.Name = "set_search_engine"
	set := func(v string) string {
		c.Function.Arguments = string(encode(obj{"url": v}))
		out, err := j.tool(c, "切换搜索引擎")
		must(err)
		return out
	}
	for _, v := range []string{"https://127.0.0.1/?q={query}", "https://{query}.invalid/", "https://search.invalid/no-query"} {
		check(t, strings.Contains(set(v), "无效"))
	}
	const target = "https://search.invalid/s?term={query}&lang=zh"
	decision := "/deny "
	j.notify = func(note string) { a.task("local", decision+strings.Fields(note)[1]) }
	check(t, strings.Contains(set(target), "拒绝") && a.get("search_url:local") == "")
	decision = "/approve "
	check(t, strings.Contains(set(target), "已更新") && a.get("search_url:local") == target && a.get("search_url:phone") == "")
	check(t, j.searchURL("a &b") == "https://search.invalid/s?term=a+%26b&lang=zh")
	check(t, strings.Contains(set("default"), "已更新") && a.get("search_url:local") == "")
}
