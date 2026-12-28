package main

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
)

func TestSetup(t *testing.T) {
	a := open(t.TempDir() + "/app")
	defer a.db.Close()
	a.http.Transport = wire(func(*http.Request) string { return `{"choices":[{"message":{"content":"ok"}}]}` })
	t.Setenv("LITE_TEST_SETUP", "memory-only")
	input = bufio.NewReader(strings.NewReader("https://setup.invalid/v1\nvendor-main\nLITE_TEST_SETUP\ny\n\n"))
	a.setup()
	c := read(a.dir + "config.yaml")
	check(t, a.get("done") == "yes" && strings.Contains(c, "providers:") && strings.Contains(c, "api_key_env: LITE_TEST_SETUP") && !strings.Contains(c, "memory-only") && read(a.dir+"secrets/model") == "")
}
func TestExistingSetup(t *testing.T) {
	dir := configDir(t)
	a := open(dir)
	defer a.db.Close()
	a.reply("local", "/model fast")
	a.http.Transport = wire(func(r *http.Request) string {
		check(t, r.URL.Host == "direct.invalid" && r.Header.Get("Authorization") == "Bearer direct-test")
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	input = bufio.NewReader(strings.NewReader("y\n\n"))
	a.setup()
	check(t, read(a.dir+"config.yaml") == sampleConfig && a.profile("local").Alias == "fast")
}
