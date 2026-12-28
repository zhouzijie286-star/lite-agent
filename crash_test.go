package main

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCrash(t *testing.T) {
	b := binding{"tg", "bot", "me", "fake", ""}
	batch := []event{{"1", "me", "one", "", nil}, {"2", "me", "two", "", nil}}
	if stage := os.Getenv("LITE_TEST_PHASE"); stage != "" {
		a := open(os.Getenv("LITE_TEST_DIR"))
		if stage == "before" {
			a.exec("begin")
			a.put(b.cursor(), "9")
			a.exec("insert into events(route,native,input) values('temp','9','partial')")
		} else {
			a.accept(b, batch, "3")
		}
		os.Exit(17)
	}
	dir := t.TempDir() + "/app"
	for _, stage := range []string{"before", "after"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCrash$")
		cmd.Env = append(os.Environ(), "LITE_TEST_PHASE="+stage, "LITE_TEST_DIR="+dir)
		err := cmd.Run()
		check(t, err != nil && cmd.ProcessState.ExitCode() == 17)
		a := open(dir)
		if stage == "before" {
			check(t, a.get(b.cursor()) == "" && a.num("select count(*) from events") == 0)
		} else {
			check(t, a.get(b.cursor()) == "3" && a.num("select count(*) from events") == 2)
			a.accept(b, batch, "3")
			a.cfg = testConfig(t, "https://model.invalid", "test")
			n := 0
			a.http.Transport = wire(func(r *http.Request) string {
				n++
				if r.URL.Host == "model.invalid" {
					return `{"choices":[{"message":{"content":"ok"}}]}`
				}
				return ""
			})
			a.drain(b)
			a.recoverSends()
			a.drain(b)
			check(t, n == 4 && a.num("select count(*) from events where state='unknown'") == 2)
		}
		a.db.Close()
	}
}
func TestBadKey(t *testing.T) {
	a := open(t.TempDir() + "/app")
	defer a.db.Close()
	t.Setenv("LITE_TEST_SETUP", "bad")
	input = bufio.NewReader(strings.NewReader("https://setup.invalid/v1\nvendor-main\nLITE_TEST_SETUP\ny\n"))
	a.http.Transport = authWire{}
	func() { defer func() { check(t, recover() == "verification failed") }(); a.setup() }()
	check(t, a.get("done") == "" && read(a.dir+"secrets/model") == "")
	t.Setenv("LITE_TEST_SETUP", "good")
	input = bufio.NewReader(strings.NewReader("y\n\n"))
	a.setup()
	check(t, a.get("done") == "yes" && read(a.dir+"secrets/model") == "")
}

type authWire struct{}

func (authWire) RoundTrip(r *http.Request) (*http.Response, error) {
	status := 200
	if r.Header.Get("Authorization") == "Bearer bad" {
		status = 401
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"OK"}}]}`))}, nil
}
func TestTools(t *testing.T) {
	a := open(t.TempDir() + "/app")
	defer a.db.Close()
	for i := 0; i < 8; i++ {
		turn := []msg{{Role: "user", Content: "query"}, {Role: "assistant", Calls: []byte(`[{"id":"call"}]`)}, {Role: "tool", Call: "call", Content: strings.Repeat("x", 1000)}, {Role: "assistant", Content: "done"}}
		a.exec("insert into turns(s,body) values(?,?)", "s", string(encode(turn)))
	}
	a.put("scope", "read-only")
	a.cfg = testConfig(t, "https://model.invalid", "test")
	a.http.Transport = wire(func(*http.Request) string { return `{"choices":[{"message":{"content":"压缩资料"}}]}` })
	j := a.newRun("local")
	defer j.cancel()
	must(j.compact("s", 6500, false))
	m := a.history("s")
	check(t, strings.Contains(m[0].Content, "摘要") && len(m) > 4)
	for i := 1; i < len(m); i += 4 {
		check(t, m[i+1].Calls != nil && m[i+2].Call == "call")
	}
	check(t, a.num("select count(*) from turns where length(body)>1000") == 8 && a.get("scope") == "read-only")
}
