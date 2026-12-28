package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestInstanceProtection(t *testing.T) {
	a := fixture(t)
	for _, p := range []string{"/run/lite-demo-auth/key", "/opt/lite-agent-demo/bin", "/etc/systemd/system/lite-agent-demo.service"} {
		if !a.private(p) {
			t.Errorf("unprotected file: %s", p)
		}
	}
	for _, p := range []string{"/run/lite-demo-auth/key", "/var/lib/private/lite-agent-demo/secrets/key", "/var/lib/lite-agent-demo/data/db"} {
		if !protected.MatchString("cat " + p) {
			t.Errorf("unprotected shell path: %s", p)
		}
	}
	if a.private("/opt/other/bin") || protected.MatchString("cat /var/lib/other/data/db") {
		t.Error("unrelated path matched")
	}
}

func TestDefaultWorker(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORK", a.dir+"work")
	t.Setenv("LITE_WORKER", "")
	if err := os.Unsetenv("LITE_WORKER"); err != nil {
		t.Fatal(err)
	}
	uid := os.Geteuid()
	if got := a.reply("local", "/doctor"); !strings.HasPrefix(got, fmt.Sprintf("Agent UID=%d · Shell UID=%d ", uid, uid)) {
		t.Errorf("default identity: %s", got)
	}
	if got := a.reply("local", "/workspace"); !strings.Contains(got, fmt.Sprintf("绝对路径模式：%t", uid == 0)) {
		t.Errorf("default file mode: %s", got)
	}
	j := a.newRun("local")
	defer j.cancel()
	path := t.TempDir() + "/sample"
	save(path, []byte("sample-content"))
	v, err := j.file("read", arguments{Path: path})
	if err != nil || strings.Contains(v, "sample-content") != (uid == 0) {
		t.Errorf("default file read: %s, %v", v, err)
	}
	a.put("policy:local", "strict")
	if v, err := j.terminal(arguments{Text: "id -u"}); err != nil || !strings.Contains(v, "拒绝") {
		t.Errorf("strict without approval: %s, %v", v, err)
	}
}

func TestInvalidWorkerDoesNotRunAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root only")
	}
	a := fixture(t)
	for _, name := range []string{"", "invalid/worker"} {
		t.Setenv("LITE_WORKER", name)
		if _, err := a.worker(t.Context(), "/bin/true"); err == nil || workerAccount() == "root" {
			t.Fatalf("invalid explicit worker %q accepted", name)
		}
	}
}

func TestWorkShell(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_TEST_MAIN", "not-for-worker")
	t.Setenv("LITE_WORK", "/")
	t.Setenv("LITE_WORKER", "nobody")
	j := a.newRun("local")
	defer j.cancel()
	j.notify = func(string) { t.Fatal("ordinary shell prompted") }
	v, e := j.terminal(arguments{Text: `uname -a | cut -d' ' -f1; date +%Y; id -u; test -z "$LITE_TEST_MAIN"`})
	if e != nil || !strings.Contains(v, "Linux") || os.Geteuid() == 0 && !strings.Contains(v, "65534") {
		t.Fatal(v, e)
	}
}
func TestWorkRisk(t *testing.T) {
	a := fixture(t)
	a.notices.Store("local", func(s string) { a.task("local", "/deny "+strings.Fields(s)[1]) })
	j, _ := a.start("local", 0)
	defer j.finish()
	asked := 0
	fn := j.notify
	j.notify = func(s string) { asked++; fn(s) }
	for _, line := range []string{"rm -rf ./nonexistent-example", "rm -fr ./nonexistent-example", "echo x && rm --recursive ./nonexistent-example", "echo 'DROP DATABASE demo'"} {
		v, _ := j.terminal(arguments{Text: line})
		check(t, strings.Contains(v, "拒绝"))
	}
	check(t, asked == 4)
}
func TestWorkOrdinary(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	j.notify = func(string) { t.Fatal("ordinary prompt") }
	for _, x := range []struct{ name, p, v string }{{"mkdir", "project", ""}, {"write", "project/test", "v1"}, {"move", "project/test", "project/renamed"}, {"read", "project/renamed", ""}, {"delete", "project/renamed", ""}} {
		v, e := j.file(x.name, arguments{Path: x.p, Text: x.v})
		if e != nil || strings.Contains(v, "拒绝") || x.name == "read" && !strings.Contains(v, "v1") {
			t.Fatal(x, v, e)
		}
	}
	_, e := os.Stat(a.dir + "work/project/renamed")
	check(t, os.IsNotExist(e))
}
func TestWorkFixed(t *testing.T) {
	for _, policy := range []string{"normal", "strict"} {
		for _, file := range []string{"AGENTS.md", "SOUL.md", "IDENTITY.md", "USER.md", "TOOLS.md", "MEMORY.md"} {
			t.Run(policy+"/"+file, func(t *testing.T) {
				a := fixture(t)
				a.put("policy:phone", policy)
				path := a.ws + file
				old, next := "before-"+file, "after-"+file
				save(path, []byte(old))
				decision, prompts := "/deny ", 0
				a.notices.Store("phone", func(s string) {
					prompts++
					check(t, read(path) == old && strings.Contains(s, old) && strings.Contains(s, next))
					a.task("phone", decision+strings.Fields(s)[1])
				})
				j, _ := a.start("phone", 0)
				var c call
				c.Function.Name = "write"
				c.Function.Arguments = string(encode(obj{"path": "workspace/" + file, "text": next}))
				v, err := j.tool(c, "")
				if err != nil || prompts != 1 || !strings.Contains(v, "拒绝") || read(path) != old {
					t.Fatalf("deny: prompts=%d result=%q err=%v", prompts, v, err)
				}
				decision = "/approve "
				v, err = j.tool(c, "")
				if err != nil || prompts != 2 || !strings.Contains(v, "已") || read(path) != next {
					t.Fatalf("approve: prompts=%d result=%q err=%v", prompts, v, err)
				}
				j.finish()
				a.reply("phone", "/remember ABC")
				check(t, prompts == 2 && !strings.Contains(read(a.ws+"MEMORY.md"), "ABC"))
			})
		}
	}
}
func TestWorkDelegate(t *testing.T) {
	a := fixture(t)
	save(a.ws+"USER.md", []byte("TOPPRIVATE"))
	var stage int
	a.http.Transport = wire(func(r *http.Request) string {
		b, _ := io.ReadAll(r.Body)
		s := string(b)
		stage++
		switch stage {
		case 1:
			return toolResponse("delegate", `{"tasks":[{"goal":"inspect","context":"fixture"}]}`)
		case 2:
			if !strings.Contains(s, "inspect") || !strings.Contains(s, "fixture") || strings.Contains(s, "TOPPRIVATE") || strings.Contains(s, `"name":"delegate"`) || !strings.Contains(s, `"name":"list"`) {
				return `{}`
			}
			return toolResponse("list", `{"path":"."}`)
		case 3:
			if strings.Contains(s, `"role":"tool"`) {
				return `{"choices":[{"message":{"content":"childOK"}}]}`
			}
		case 4:
			if strings.Contains(s, "childOK") && strings.Contains(s, `"name":"write"`) {
				return toolResponse("write", `{"path":"ok","text":"parent"}`)
			}
		case 5:
			return `{"choices":[{"message":{"content":"done"}}]}`
		}
		return `{}`
	})
	s := a.reply("local", "task")
	if s != "done" || read(a.dir+"work/ok") != "parent" {
		t.Fatal(stage, s)
	}
}
func TestWorkBudget(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	_, has := j.ctx.Deadline()
	check(t, !has && j.p.Calls == 0 && j.p.Tokens == 0)
	a.http.Transport = wire(func(*http.Request) string { return `{"choices":[{"message":{"content":"ok"}}]}` })
	for k := 0; k < 30; k++ {
		_, e := j.ask([]msg{{Role: "user", Content: fmt.Sprint(k)}}, nil)
		check(t, e == nil)
	}
	p := a.profile("local")
	p.Calls = 2
	p.TaskSeconds = 90
	a.cfg.Models[p.Alias] = p
	k := a.newRun("local")
	defer k.cancel()
	deadline, ok := k.ctx.Deadline()
	check(t, ok && time.Until(deadline) > time.Minute)
}
func TestWorkHost(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root only")
	}
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	t.Setenv("LITE_WORK", a.dir+"work")
	j := a.newRun("local")
	defer j.cancel()
	v, e := j.terminal(arguments{Text: "id -u; uname -a"})
	if e != nil || !strings.HasPrefix(v, "exit=0\n0\nLinux") {
		t.Fatal(v, e)
	}
	v, e = j.terminal(arguments{Text: "echo test > SOUL.md"})
	if e != nil || !strings.Contains(v, "拒绝") {
		t.Fatal(v, e)
	}
	v, e = j.terminal(arguments{Text: "printf test > script.sh; sh -c 'cat script.sh'"})
	check(t, e == nil && strings.Contains(v, "test"))
}
func TestWorkStopHost(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	j, _ := a.start("local", 0)
	defer j.finish()
	done := make(chan error, 1)
	go func() { _, e := j.terminal(arguments{Text: "touch started; sleep 40 | cat"}); done <- e }()
	for i := 0; i < 100; i++ {
		if _, e := os.Stat(a.workDir() + "/started"); e == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	a.task("local", "/stop")
	select {
	case e := <-done:
		check(t, e != nil)
	case <-time.After(2 * time.Second):
		t.Fatal("command survived")
	}
}
func TestWorkHostFiles(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	j := a.newRun("local")
	defer j.cancel()
	path := t.TempDir() + "/outside"
	v, e := j.file("write", arguments{Path: path, Text: "host"})
	if e != nil || read(path) != "host" {
		t.Fatal(v, e)
	}
	v, _ = j.file("read", arguments{Path: a.dir + "data/state.db"})
	check(t, strings.Contains(v, "拒绝"))
	v, _ = j.file("write", arguments{Path: a.ws + "./USER.md", Text: "bypass"})
	check(t, strings.Contains(v, "拒绝") && read(a.ws+"USER.md") != "bypass")
}
func TestWorkMenus(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	check(t, !strings.Contains(a.system(), "当前仅支持对话"))
	check(t, strings.Contains(a.reply("phone", "/permissions"), "normal"))
	j := a.newRun("phone")
	defer j.cancel()
	var seen []string
	j.notify = func(s string) {
		seen = append(seen, s)
		if strings.Contains(s, "/approve ") {
			j.decision <- false
		}
	}
	v, e := j.file("write", arguments{Path: a.workDir() + "/note.txt", Text: "plain"})
	if e != nil || v != "已写入" || read(a.workDir()+"/note.txt") != "plain" {
		t.Fatalf("write=%q err=%v notes=%v", v, e, seen)
	}
	v, _ = j.file("write", arguments{Path: "workspace/SOUL.md", Text: "changed"})
	if !strings.Contains(strings.Join(seen, "\n"), "/approve ") || strings.Contains(read(a.ws+"SOUL.md"), "changed") {
		t.Fatalf("soul=%q notes=%v", read(a.ws+"SOUL.md"), seen)
	}
	v, _ = j.file("write", arguments{Path: "workspace/AGENTS.md", Text: "changed"})
	check(t, strings.Contains(strings.Join(seen, "\n"), "/approve ") && !strings.Contains(read(a.ws+"AGENTS.md"), "changed"))
	save(a.ws+"memory/2026-01-01.md", []byte(strings.Repeat("sample "+strings.Repeat("a", 308)+"end\n", 8)))
	check(t, strings.Count(a.search("sample"), "end") == 8)
	a.cfg = loadConfig(configDir(t) + "/config.yaml")
	check(t, strings.Contains(a.reply("phone", "/model fast"), "fast") && a.profile("phone").Alias == "fast")
}
func TestWorkSkills(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	j := a.newRun("local")
	defer j.cancel()
	for _, x := range []struct{ name, p, v string }{{"mkdir", "workspace/skills/demo", ""}, {"write", "workspace/skills/demo/SKILL.md", "description"}, {"write", "workspace/skills/demo/run.sh", "printf success"}} {
		v, e := j.file(x.name, arguments{Path: x.p, Text: x.v})
		if e != nil || strings.Contains(v, "拒绝") {
			t.Fatal(v, e)
		}
	}
	var c call
	c.Function.Name = "run_skill"
	c.Function.Arguments = `{"path":"demo"}`
	s, e := j.tool(c, "")
	check(t, e == nil && strings.Contains(s, "success") && strings.Contains(a.reply("local", "/skills"), "demo"))
	j.file("write", arguments{Path: "workspace/skills/demo/run.sh", Text: "echo 'rm -rf x'"})
	s, _ = j.tool(c, "")
	check(t, strings.Contains(s, "拒绝"))
}
func TestWorkWeb(t *testing.T) {
	a := fixture(t)
	j := a.newRun("local")
	defer j.cancel()
	j.notify = func(string) { t.Fatal("web approval") }
	check(t, !strings.Contains(string(encode(j.schemas())), "经审批"))
	for _, u := range []string{"http://[::1]:8001/", "https://192.168.10.1:8080/", "http://example.org/"} {
		j.cancel()
		v, _ := j.web("web_fetch", arguments{URL: u})
		if strings.Contains(v, "拒绝") {
			t.Fatal(v)
		}
	}
}
func TestWorkSecretFilter(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_TEST_MAIN", "example-value-not-a-real-key")
	t.Setenv("LITE_WORKER", "root")
	j := a.newRun("local")
	defer j.cancel()
	s, _ := j.terminal(arguments{Text: "printf example-value-not-a-real-key"})
	check(t, !strings.Contains(s, os.Getenv("LITE_TEST_MAIN")) && strings.Contains(s, "已隐藏"))
}
func TestWorkPreserveMode(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	j := a.newRun("local")
	defer j.cancel()
	path := a.workDir() + "/tool.sh"
	must(os.WriteFile(path, []byte("old"), 0700))
	v, e := j.file("write", arguments{Path: path, Text: "new"})
	st, err := os.Stat(path)
	if err != nil || e != nil || st.Mode().Perm() != 0700 || read(path) != "new" {
		t.Fatal(v, err, e, st.Mode())
	}
}
func TestWorkDoctor(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root only")
	}
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	ok := false
	a.http.Transport = wire(func(*http.Request) string { t.Fatal("unexpected network"); return "" })
	v := a.reply("local", "/doctor")
	ok = strings.Contains(v, "Shell UID=0") && strings.Contains(v, "Linux")
	if !ok {
		t.Fatal(v)
	}
}
func TestWorkChildPrivacy(t *testing.T) {
	a := fixture(t)
	t.Setenv("LITE_WORKER", "root")
	j := a.newRun("local")
	defer j.cancel()
	dir := t.TempDir()
	save(dir+"/note", []byte("fake-private-sentinel"))
	stage := 0
	a.http.Transport = wire(func(r *http.Request) string {
		stage++
		if stage == 1 {
			return toolResponse("read", string(encode(obj{"path": dir + "/note"})))
		}
		return `{"choices":[{"message":{"content":"unexpected"}}]}`
	})
	v := j.child(assignment{Goal: "read"})
	if !strings.Contains(v, "拒绝") || stage != 1 {
		t.Fatal(v, stage)
	}
}
