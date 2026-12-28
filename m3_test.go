package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T) *app {
	t.Helper()
	a := open(t.TempDir() + "/app")
	t.Cleanup(func() { a.db.Close() })
	a.cfg = testConfig(t, "https://model.invalid", "vendor-main")
	return a
}
func TestM3Profile(t *testing.T) {
	a := fixture(t)
	var last string
	a.http.Transport = wire(func(r *http.Request) string {
		p, _ := io.ReadAll(r.Body)
		last = string(p)
		return `{"usage":{"prompt_tokens":12,"completion_tokens":9},"choices":[{"message":{"content":"ok"}}]}`
	})
	check(t, strings.Contains(a.reply("local", "/think max"), "max"))
	a.reply("local", strings.Repeat("汉", 17000))
	var x obj
	must(json.Unmarshal([]byte(last), &x))
	check(t, x["reasoning_effort"] == "max" && x["thinking"] == nil && x["max_tokens"].(float64) > 1024)
	check(t, strings.Contains(a.reply("local", "/usage"), "21"))
	a.reply("local", "/new")
	fresh := a.reply("local", "/usage")
	check(t, strings.Contains(fresh, "暂无用量报告") && !strings.Contains(fresh, "调用：1 次"))
	a.reply("local", "/think none")
	a.reply("local", "hello")
	check(t, strings.Contains(last, `"reasoning_effort":"none"`) && !strings.Contains(last, "disabled"))
}
func TestM3History(t *testing.T) {
	a := fixture(t)
	var last string
	a.http.Transport = wire(func(r *http.Request) string {
		p, _ := io.ReadAll(r.Body)
		last = string(p)
		if strings.Contains(last, "压缩已完成") {
			return `{"choices":[{"message":{"content":"压缩事实"}}]}`
		}
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	for i := 0; i < 32; i++ {
		a.exec("insert into turns(s,body) values(?,?)", "local/", string(encode([]msg{{Role: "user", Content: strings.Repeat("汉", 300) + string(rune('A'+i))}, {Role: "assistant", Content: "yes"}})))
	}
	a.reply("local", "now")
	check(t, strings.Contains(last, "汉A"))
	a.reply("local", "/compact")
	a.reply("local", "next")
	check(t, strings.Contains(last, "压缩事实") && !strings.Contains(last, "汉A") && a.num("select count(*) from turns") == 34)
}
func TestM3Stop(t *testing.T) {
	a := fixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan string, 1)
	defer close(release)
	a.http.Transport = wire(func(r *http.Request) string {
		if r.Context().Done() == nil {
			return `{}`
		}
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return `{"choices":[{"message":{"content":"late"}}]}`
	})
	go func() { done <- a.reply("local", "slow") }()
	<-entered
	if !strings.Contains(a.reply("local", "/status"), "运行") {
		release <- struct{}{}
		<-done
		t.Fatal("status missing active task")
	}
	check(t, strings.Contains(a.reply("local", "/stop"), "停止"))
	select {
	case s := <-done:
		check(t, !strings.Contains(s, "late"))
	case <-time.After(time.Second):
		t.Fatal("blocked")
	}
	check(t, a.num("select count(*) from turns") == 0)
}
func TestM3Workers(t *testing.T) {
	a := fixture(t)
	save(a.ws+"USER.md", []byte("PRIVATE"))
	var kids, peak, final, active atomic.Int32
	var leak atomic.Bool
	a.http.Transport = wire(func(r *http.Request) string {
		b, _ := io.ReadAll(r.Body)
		s := string(b)
		if strings.Contains(s, "独立子任务") {
			if strings.Contains(s, "PRIVATE") || strings.Contains(s, "tools") || strings.Count(s, "piece") != 1 {
				leak.Store(true)
			}
			kids.Add(1)
			v := active.Add(1)
			for old := peak.Load(); old < v; old = peak.Load() {
				if peak.CompareAndSwap(old, v) {
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
			active.Add(-1)
			return `{"choices":[{"message":{"content":"证据X"}}]}`
		}
		if strings.Contains(s, "证据X") {
			final.Add(1)
			return `{"choices":[{"message":{"content":"汇总"}}]}`
		}
		return toolResponse("delegate", `{"parts":[1,2,3,4]}`)
	})
	ans := a.reply("local", "piece1\n---\npiece2\n---\npiece3\n---\npiece4")
	check(t, ans == "汇总" && kids.Load() == 4 && peak.Load() == 3 && final.Load() == 1 && !leak.Load())
	a.reply("local", "/new")
	p := a.profile("local")
	p.Calls = 2
	a.cfg.Models[p.Alias] = p
	check(t, strings.Contains(a.reply("local", "piece1\n---\npiece2\n---\npiece3\n---\npiece4"), "预算"))
}
func toolResponse(name, args string) string {
	return string(encode(obj{"choices": []obj{{"message": obj{"tool_calls": []obj{{"id": "call", "type": "function", "function": obj{"name": name, "arguments": args}}}}}}}))
}
func TestM3Files(t *testing.T) {
	// Exercise work-directory-only mode even when tests run as root.
	t.Setenv("LITE_WORKER", "")
	a := fixture(t)
	p := a.dir + "work/"
	must(os.MkdirAll(p, 0700))
	must(os.Symlink(a.ws+"USER.md", p+"link"))
	j := a.newRun("local")
	defer j.cancel()
	for _, s := range []string{"../workspace/USER.md", "link", "/etc/passwd"} {
		var c call
		c.Function.Name = "read"
		c.Function.Arguments = string(encode(obj{"path": s}))
		v, _ := j.tool(c, "")
		check(t, strings.Contains(v, "拒绝"))
	}
	notices := make(chan string, 2)
	a.notices.Store("local", func(s string) { notices <- s })
	var n atomic.Int32
	a.http.Transport = wire(func(*http.Request) string {
		if n.Add(1)%2 == 1 {
			return toolResponse("write", `{"path":"workspace/SOUL.md","text":"hello"}`)
		}
		return `{"choices":[{"message":{"content":"done"}}]}`
	})
	done := make(chan string, 1)
	go func() { done <- a.reply("local", "save") }()
	select {
	case msg := <-notices:
		code := strings.Fields(msg)[1]
		check(t, strings.Contains(a.reply("else", "/approve "+code), "空闲"))
		a.reply("local", "/approve "+code)
		check(t, <-done == "done" && strings.Contains(read(a.ws+"SOUL.md"), "hello"))
		check(t, !strings.Contains(a.reply("local", "/approve "+code), "已处理"))
	case <-time.After(time.Second):
		t.Fatal("no approval")
	}
}
func TestM3Menu(t *testing.T) {
	a := fixture(t)
	for _, v := range []string{"/sessions", "/context", "/settings", "/help", "/model", "/version"} {
		a.http.Transport = wire(func(*http.Request) string { t.Fatal("command sent to model"); return "" })
		check(t, len(a.reply("local", v)) > 0)
	}
	b := binding{"tg", "bot", "42", "fake", ""}
	var count int
	a.http.Transport = wire(func(r *http.Request) string {
		p, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "sendMessage") {
			count++
			if count == 1 {
				check(t, strings.Contains(string(p), "inline_keyboard"))
			}
			return `{"ok":true,"result":{"message_id":123}}`
		}
		return `{}`
	})
	a.deliver(b, "/help", a.reply(b.route(), "/help"), "")
	a.deliver(b, "chat", strings.Repeat("汉", 8000), "")
	check(t, count >= 4)
}
func TestM3Callback(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	a.http.Transport = wire(func(r *http.Request) string {
		if strings.HasSuffix(r.URL.Path, "getUpdates") {
			return `{"ok":true,"result":[{"update_id":5,"callback_query":{"id":"a","from":{"id":42},"message":{"chat":{"type":"private","id":42}},"data":"/think high"}},{"update_id":6,"callback_query":{"id":"b","from":{"id":43},"message":{"chat":{"type":"private","id":42}},"data":"/stop"}}]}`
		}
		return `{"ok":true}`
	})
	es, _, e := a.poll(b, "")
	check(t, e == nil && len(es) == 1 && es[0].Text == "/think high")
}
func TestM3ControlLane(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	a.accept(b, []event{{"1", "42", "slow", "", nil}}, "2")
	ready := make(chan bool)
	done := make(chan bool)
	a.http.Transport = wire(func(r *http.Request) string {
		if r.URL.Host == "model.invalid" {
			close(ready)
			select {
			case <-r.Context().Done():
			case <-time.After(1500 * time.Millisecond):
			}
			return `{}`
		}
		return `{"ok":true,"result":{"message_id":1}}`
	})
	go func() { a.drain(b); close(done) }()
	<-ready
	a.accept(b, []event{{"2", "42", "/stop", "", nil}}, "3")
	select {
	case <-done:
		check(t, a.num("select count(*) from events where state='sent'") == 2)
	case <-time.After(time.Second):
		<-done
		t.Fatal("stop queued behind model")
	}
}

func TestStopNotBlockedByReceipt(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	hold := make(chan struct{})
	a.http.Transport = wire(func(r *http.Request) string {
		if r.URL.Host == "model.invalid" {
			<-r.Context().Done()
			return `{}`
		}
		if strings.Contains(r.URL.Path, "sendMessage") {
			var body obj
			must(json.NewDecoder(r.Body).Decode(&body))
			if strings.Contains(fmt.Sprint(body["text"]), "空闲") {
				<-hold
			}
		}
		return `{"ok":true,"result":{"message_id":1}}`
	})
	must(a.accept(b, []event{{ID: "1", From: "42", Text: "slow"}}, "2"))
	go a.drain(b)
	time.Sleep(100 * time.Millisecond)
	must(a.accept(b, []event{{ID: "2", From: "42", Text: "/status"}, {ID: "3", From: "42", Text: "/stop"}}, "4"))
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && a.num("select count(*) from jobs where state='已取消或超时'") == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	close(hold)
	check(t, a.num("select count(*) from jobs where state='已取消或超时'") == 1)
}
func TestM3SSE(t *testing.T) {
	a := fixture(t)
	p := a.profile("local")
	p.Stream = true
	a.cfg.Models[p.Alias] = p
	a.http.Transport = wire(func(r *http.Request) string {
		b, _ := io.ReadAll(r.Body)
		check(t, strings.Contains(string(b), `"stream":true`))
		return "data: {\"choices\":[{\"delta\":{\"content\":\"A\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"B\"}}]}\n\ndata: [DONE]\n\n"
	})
	check(t, a.reply("local", "test") == "AB")
}
func TestM3Conflict(t *testing.T) {
	a := fixture(t)
	ch := make(chan string, 2)
	done := make(chan string, 2)
	for _, key := range []string{"a", "b"} {
		a.notices.Store(key, func(s string) { ch <- key + " " + strings.Fields(s)[1] })
		j, _ := a.start(key, 0)
		go func() {
			v, _ := j.file("write", arguments{Path: "workspace/SOUL.md", Text: j.route})
			j.finish()
			done <- v
		}()
	}
	first, second := strings.Fields(<-ch), strings.Fields(<-ch)
	a.task(first[0], "/approve "+first[1])
	check(t, <-done == "已写入")
	a.task(second[0], "/approve "+second[1])
	check(t, strings.Contains(<-done, "冲突") && strings.Contains(read(a.ws+"SOUL.md"), first[0]))
}
func TestM3Web(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	check(t, strings.Contains(string(encode(j.schemas())), "web_search"))
	var c call
	c.Function.Name = "web_fetch"
	for _, u := range []string{"file:///etc/hosts", "http://169.254.169.254/", "https://[fe80::1]/", "https://user@a.example/"} {
		c.Function.Arguments = string(encode(obj{"url": u}))
		v, e := j.tool(c, "")
		check(t, e == nil && strings.Contains(v, "拒绝"))
	}
}
func TestM3ApprovalStop(t *testing.T) {
	a := fixture(t)
	ch := make(chan string, 1)
	a.notices.Store("local", func(v string) { ch <- v })
	for _, mode := range []string{"deny", "expire", "stop", "steer"} {
		j, ok := a.start("local", 0)
		check(t, ok)
		done := make(chan bool)
		go func() {
			_, _ = j.file("write", arguments{Path: "workspace/SOUL.md", Text: "not granted"})
			done <- true
		}()
		code := strings.Fields(<-ch)[1]
		switch mode {
		case "deny":
			a.task("local", "/deny "+code)
		case "stop":
			a.task("local", "/stop")
		case "steer":
			a.task("local", "/steer change")
		case "expire":
			j.mu.Lock()
			j.deadline = time.Now().Add(-time.Hour)
			j.mu.Unlock()
			check(t, strings.Contains(a.task("local", "/approve "+code), "无效"))
			j.cancel()
		}
		<-done
		j.finish()
		check(t, read(a.ws+"SOUL.md") != "not granted")
	}
}
func TestM3InterruptedEffect(t *testing.T) {
	dir := t.TempDir() + "/test"
	a := open(dir)
	b := binding{"tg", "bot", "1", "fake", ""}
	a.accept(b, []event{{"1", "1", "save", "", nil}}, "2")
	a.exec("insert into effects values('e',?,1,'started','write')", b.route())
	save(a.dir+"work/out", []byte("original"))
	a.db.Close()
	a = open(dir)
	defer a.db.Close()
	a.drain(b)
	check(t, a.num("select count(*) from events where state='unknown'") == 1 && a.num("select count(*) from effects where state='unknown'") == 1 && read(a.dir+"work/out") == "original")
}
func TestM3ProfileRouting(t *testing.T) {
	dir := t.TempDir() + "/app"
	must(os.MkdirAll(dir, 0700))
	save(dir+"/config.yaml", []byte(sampleConfig))
	a := open(dir)
	defer a.db.Close()
	t.Setenv("LITE_TEST_ALT", "dummy")
	a.http.Transport = wire(func(r *http.Request) string {
		check(t, r.URL.Host == "alt.invalid" && r.Header.Get("Authorization") == "Bearer dummy")
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	a.reply("local", "/model custom")
	check(t, a.reply("local", "hello") == "ok")
	check(t, strings.Contains(a.reply("local", "/about"), "alt.invalid"))
}
func TestM3Artifact(t *testing.T) {
	a := fixture(t)
	var last string
	for i := 0; i < 600; i++ {
		must(os.WriteFile(a.dir+"work/"+randomID(), nil, 0600))
	}
	a.http.Transport = wire(func(r *http.Request) string {
		b, _ := io.ReadAll(r.Body)
		if last == "" {
			last = "called"
			return toolResponse("list", `{"path":"."}`)
		}
		last = string(b)
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	check(t, a.reply("local", "list") == "ok" && strings.Contains(last, "完整结果") && len(last) < 18000)
}
func TestM3QueuedStop(t *testing.T) {
	a := fixture(t)
	a.http.Transport = wire(func(*http.Request) string { return `{}` })
	b := binding{"tg", "bot", "1", "fake", ""}
	a.accept(b, []event{{"1", "1", "save", "", nil}, {"2", "1", "/stop", "", nil}}, "3")
	check(t, a.num("select count(*) from events where state='pending'") == 1)
}
func TestM3CrashAfterWrite(t *testing.T) {
	b := binding{"tg", "bot", "1", "fake", ""}
	if dir := os.Getenv("LITE_CRASH_M3"); dir != "" {
		a := open(dir)
		a.accept(b, []event{{"1", "1", "save", "", nil}}, "2")
		j, _ := a.start(b.route(), 1)
		j.effect("write", func() (string, error) { save(a.dir+"work/marker", []byte("once")); os.Exit(41); return "", nil })
		t.Fatal("did not exit")
	}
	dir := t.TempDir() + "/app"
	cmd := exec.Command(os.Args[0], "-test.run=^TestM3CrashAfterWrite$")
	cmd.Env = append(os.Environ(), "LITE_CRASH_M3="+dir)
	check(t, cmd.Run() != nil && cmd.ProcessState.ExitCode() == 41)
	a := open(dir)
	defer a.db.Close()
	a.http.Transport = wire(func(*http.Request) string { t.Fatal("replay"); return "" })
	a.drain(b)
	check(t, a.num("select count(*) from events where state='unknown'") == 1 && read(a.dir+"work/marker") == "once")
}
func TestM3FTS(t *testing.T) {
	a := fixture(t)
	a.search("长期")
	var raw string
	must(a.db.QueryRow("select sql from sqlite_master where name='idx'").Scan(&raw))
	check(t, strings.Contains(raw, "fts5") == (a.num("select sqlite_compileoption_used('ENABLE_FTS5')") == 1))
}
func TestM3ShutdownWorkers(t *testing.T) {
	a := fixture(t)
	start := make(chan bool, 3)
	var calls atomic.Int32
	a.http.Transport = wire(func(r *http.Request) string {
		if calls.Add(1) == 1 {
			return toolResponse("delegate", `{"parts":[1,2,3,4]}`)
		}
		start <- true
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
		return toolResponse("write", `{"path":"x","text":"unexpected"}`)
	})
	done := make(chan string, 1)
	go func() { done <- a.reply("local", "a\n---\nb\n---\nc\n---\nd") }()
	for i := 0; i < 3; i++ {
		<-start
	}
	a.reply("local", "/stop")
	<-done
	check(t, calls.Load() == 4 && a.num("select count(*) from effects") == 0 && a.num("select count(*) from turns") == 0)
}
func TestM3Fenced(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	for _, name := range []string{"skill", "history", "attachment", "approve"} {
		var c call
		c.Function.Name = name
		c.Function.Arguments = `{"text":"date"}`
		s, e := j.tool(c, "private")
		check(t, e == nil && strings.Contains(s, "拒绝"))
	}
	j.p.Tokens = 1
	a.http.Transport = wire(func(*http.Request) string { t.Fatal("budget exceeded"); return "" })
	_, e := j.ask([]msg{{Role: "user", Content: "x"}}, nil)
	check(t, e != nil)
}
func TestM3EnvKey(t *testing.T) {
	dir := configDir(t)
	a := open(dir)
	defer a.db.Close()
	t.Setenv("LITE_TEST_ALT", "")
	a.http.Transport = wire(func(*http.Request) string { t.Fatal("wrong key fallback"); return "" })
	check(t, strings.Contains(a.reply("local", "/model fast"), "api_key_env"))
	check(t, a.profile("local").Alias == "primary" && read(a.dir+"secrets/model") == "")
}
func TestM3CustomSetup(t *testing.T) {
	a := open(t.TempDir() + "/app")
	defer a.db.Close()
	t.Setenv("LITE_TEST_CUSTOM", "memory-only")
	input = bufio.NewReader(strings.NewReader("https://custom.invalid/v1\nvendor-main\nLITE_TEST_CUSTOM\ny\n\n"))
	a.http.Transport = wire(func(*http.Request) string { return `{"choices":[{"message":{"content":"ok"}}]}` })
	a.setup()
	check(t, a.cfg.Default == "custom" && a.profile("local").Model == "vendor-main")
}
func TestM3StopDurable(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "1", "fake", ""}
	a.accept(b, []event{{"1", "1", "slow", "", nil}}, "2")
	j, ok := a.start(b.route(), 1)
	check(t, ok)
	a.task(b.route(), "/stop")
	j.finish()
	check(t, a.num("select count(*) from events where state='pending'") == 0)
	j, ok = a.start(b.route(), 1)
	if ok {
		j.finish()
		t.Fatal("restarted cancelled job")
	}
}
func TestM3MenusRegistered(t *testing.T) {
	a := fixture(t)
	b := binding{"tg", "bot", "42", "fake", ""}
	a.http.Transport = wire(func(r *http.Request) string {
		p, _ := io.ReadAll(r.Body)
		check(t, strings.HasSuffix(r.URL.Path, "setMyCommands") && strings.Count(string(p), `"command":`) == 6 && strings.Contains(string(p), `"chat_id":"42"`))
		return `{"ok":true}`
	})
	check(t, a.register(b))
	text := a.reply(b.route(), "/model list")
	check(t, strings.Contains(string(encode(keyboard(a.panel(b.route(), "/model list", text).items))), "✓"))
}
func TestM3BudgetSafety(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	m := []msg{{Role: "user", Content: strings.Repeat("🎨", 400)}}
	j.p.Tokens = 900
	a.http.Transport = wire(func(*http.Request) string { t.Fatal("unchecked byte fallback"); return "" })
	_, e := j.ask(m, nil)
	check(t, e != nil)
}
func TestM3CLIReadOnly(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORKER", "nobody")
	t.Setenv("LITE_WORK", "/")
	a.notices.Store("local", func(v string) { a.task("local", "/approve "+strings.Fields(v)[1]) })
	j, _ := a.start("local", 0)
	defer j.finish()
	s, e := j.terminal(arguments{Text: "uname"})
	check(t, e == nil && strings.Contains(s, "Linux"))
	s, _ = j.terminal(arguments{Text: "uname -a"})
	check(t, strings.Contains(s, "Linux"))
	check(t, extract("<div>A &amp; B</div><script>drop</script>") == "A & B")
}
func TestM3CompactCancellation(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	a.exec("insert into turns(s,body) values('local/',?)", string(encode([]msg{{Role: "user", Content: "old"}})))
	a.http.Transport = wire(func(*http.Request) string { return `{}` })
	check(t, j.compact("local/", 10000, true) != nil && a.summary("local/").Through == 0 && a.history("local/")[0].Content == "old")
}
func TestM3TaskHistory(t *testing.T) {
	a := fixture(t)
	a.http.Transport = wire(func(*http.Request) string { return `{"choices":[{"message":{"content":"ok"}}]}` })
	a.reply("local", "test")
	check(t, strings.Contains(a.reply("local", "/tasks"), "完成"))
	check(t, !strings.Contains(a.reply("other", "/tasks"), "完成"))
}
