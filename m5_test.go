package main

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func m5cmd(t *testing.T, dir, bin, stdin string, args ...string) (string, error) {
	t.Helper()
	c := exec.Command(bin, args...)
	c.Env = append(os.Environ(), "LITE_HOME="+dir, "LITE_M5_RUN=1")
	c.Stdin = strings.NewReader(stdin)
	b, e := c.CombinedOutput()
	return string(b), e
}
func TestM5Entry(t *testing.T) {
	if os.Getenv("LITE_M5_RUN") == "1" {
		os.Args = append([]string{"lite-agent"}, os.Args[3:]...)
		main()
		os.Exit(0)
	}
}
func m5cli(t *testing.T, d, in string, args ...string) (string, error) {
	return m5cmd(t, d, os.Args[0], in, append([]string{"-test.run=^TestM5Entry$", "--"}, args...)...)
}
func TestM5Rescue(t *testing.T) {
	d := configDir(t)
	save(d+"/config.yaml", []byte("broken: private-marker"))
	save(d+"/broken", []byte("keep"))
	out, e := m5cli(t, d, "1\n0\n", "menu")
	if e != nil || !strings.Contains(out, "配置损坏") || strings.Contains(out, "private-marker") {
		t.Fatal(out, e)
	}
	out, e = m5cli(t, d, "y\nhttps://repair.invalid/v1\nmodel\nLITE_TEST_DIRECT\n", "repair")
	if e != nil || !strings.Contains(out, "已修复") || loadConfig(d+"/config.yaml").Default != "custom" || read(d+"/broken") != "keep" {
		t.Fatal(out, e)
	}
	if read(d+"/config.yaml") == "" || strings.Contains(read(d+"/config.yaml"), "direct-test") {
		t.Fatal("config")
	}
	out, e = m5cli(t, d, "custom\nNEW_MODEL_KEY\ny\n", "repair")
	if e != nil || loadConfig(d + "/config.yaml").Models["custom"].KeyEnv != "NEW_MODEL_KEY" {
		t.Fatal(out, e)
	}
}
func TestM5Install(t *testing.T) {
	d := t.TempDir() + "/new"
	out, e := m5cli(t, d, "https://model.invalid/v1\nfoo\nLITE_M5_KEY\nfixture-only\nn\n\nn\n0\n", "install")
	if e != nil || !strings.Contains(out, "安装完成") || read(d+"/config.yaml") == "" {
		t.Fatal(out, e)
	}
	bin := d + "/bin/lite-agent"
	st, e := os.Stat(bin)
	if e != nil || st.Mode().Perm() != 0700 {
		t.Fatal("missing private binary", e)
	}
	out, e = m5cli(t, d, "y\n", "uninstall")
	if e != nil || !strings.Contains(out, "已卸载") || read(d+"/config.yaml") == "" || read(d+"/workspace/USER.md") == "" {
		t.Fatal(out, e)
	}
	if _, e = os.Stat(bin); !os.IsNotExist(e) {
		t.Fatal("binary retained")
	}
}
func TestM5Portable(t *testing.T) {
	d := configDir(t)
	a := open(d)
	b := binding{"tg", "123", "789", "ref", ""}
	r := b.route()
	a.put("binding:tg", string(encode(b)))
	save(d+"/secrets/ref", []byte("bot-private"))
	a.put("result:x", "temp-private")
	a.put("policy:"+r, "strict")
	a.put("session:"+r, "11")
	a.exec("insert into events(handle,input) values('handle-private','/approve fake')")
	a.finishTurn(r+"/11", r, "", 0, "", []msg{{Role: "user", Content: "旧消息 direct-test bot-private"}, {Role: "assistant", Content: "好"}})
	a.schedule(r, "daily 07:10 喝水", time.Now())
	save(a.ws+"SOUL.md", []byte("人格"))
	save(a.ws+"memory/2026-01-01.md", []byte("记事"))
	must(a.db.Close())
	path := t.TempDir() + "/out.lite"
	out, e := m5cli(t, d, path+"\n", "export")
	if e != nil || !strings.Contains(out, "已导出") {
		t.Fatal(out, e)
	}
	data := read(path)
	for _, v := range []string{"bot-private", "temp-private", "handle-private", "direct-test", "/approve", "binding:tg"} {
		if strings.Contains(data, v) {
			t.Fatal("private data")
		}
	}
	dest := t.TempDir() + "/restored"
	out, e = m5cli(t, dest, path+"\ny\n", "restore")
	if e != nil || !strings.Contains(out, "已恢复") {
		t.Fatal(out, e)
	}
	a = open(dest)
	defer a.db.Close()
	if a.get("binding:tg") != "" || a.get("session:"+r) != "11" || a.get("policy:"+r) != "strict" || !strings.Contains(a.history(r + "/11")[0].Content, "旧消息") || a.num("select count(*) from timers where route=? and body='喝水'", r) != 1 || read(a.ws+"SOUL.md") != "人格" || read(a.ws+"memory/2026-01-01.md") != "记事" {
		t.Fatal("incomplete")
	}
	if _, e = m5cli(t, dest, path+"\ny\n", "restore"); e == nil {
		t.Fatal("overwrote existing data")
	}
	save(path, []byte(data[:len(data)/2]))
	dest = t.TempDir() + "/broken"
	if _, e = m5cli(t, dest, path+"\ny\n", "restore"); e == nil {
		t.Fatal("accepted damaged backup")
	}
	items, e := os.ReadDir(dest)
	if e != nil || len(items) != 0 {
		t.Fatal("partial restore")
	}
}
func TestM5Upgrade(t *testing.T) {
	d := configDir(t)
	a := open(d)
	a.put("policy:local", "strict")
	a.db.Close()
	must(os.Mkdir(d+"/bin", 0700))
	bin := d + "/bin/lite-agent"
	save(bin, []byte("old executable"))
	markInstalled(d, []byte("old executable"))
	must(os.Chmod(bin, 0700))
	pub, key, e := ed25519.GenerateKey(nil)
	must(e)
	path := t.TempDir() + "/candidate"
	out, e := m5cli(t, d, hex.EncodeToString(pub)+"\ny\n", "trust")
	if e != nil || !strings.Contains(out, "已固定") {
		t.Fatal(out, e)
	}
	attempt := func(raw []byte, sign bool) (string, error) {
		save(path, raw)
		sig := ed25519.Sign(key, raw)
		if !sign {
			sig[0] ^= 1
		}
		save(path+".sig", sig)
		return m5cli(t, d, path+"\ny\n", "upgrade")
	}
	bad := []byte("#!/bin/sh\ntouch \"$LITE_HOME/failure\"\nexit 1\n")
	if out, e = attempt(bad, false); e == nil || !strings.Contains(out, "签名") {
		t.Fatal(out, e)
	}
	if out, e = attempt(bad, true); e == nil || !strings.Contains(out, "旧版") {
		t.Fatal(out, e)
	}
	if _, e = os.Stat(d + "/failure"); !os.IsNotExist(e) || read(bin) != "old executable" {
		t.Fatal("changed live home")
	}
	raw := []byte("#!/bin/sh\necho migrated > \"$LITE_HOME/revision\"\necho lite-agent-ready-v1\n")
	if out, e = attempt(raw, true); e != nil || !strings.Contains(out, "升级完成") {
		t.Fatal(out, e)
	}
	if !bytes.Equal([]byte(read(bin)), raw) || read(d+"/revision") == "" {
		t.Fatal("new pair not active")
	}
	save(d+"/config.yaml", []byte("bad yaml"))
	save(d+"/data/state.db", []byte("bad db"))
	out, e = m5cli(t, d, "y\n", "rollback")
	if e != nil || !strings.Contains(out, "已回滚") {
		t.Fatal(out, e)
	}
	a = open(d)
	defer a.db.Close()
	if a.get("policy:local") != "strict" || read(d+"/revision") != "" || read(bin) != "old executable" {
		t.Fatal("old program and data not restored")
	}
}
func TestM5BackupPrivacy(t *testing.T) {
	d := configDir(t)
	a := open(d)
	defer a.db.Close()
	if !a.private(d + ".bak-20261227-upgrade-fixture/secrets/key") {
		t.Fatal("rollback credentials readable")
	}
}
func TestM5SessionExport(t *testing.T) {
	d := configDir(t)
	a := open(d)
	defer a.db.Close()
	a.finishTurn("local/", "local", "", 0, "", []msg{{Role: "user", Content: "旧消息 direct-test"}, {Role: "tool", Content: "temp-private"}, {Role: "assistant", Content: "/approve fake"}})
	raw := read(a.dir + a.reply("local", "/export"))
	if !strings.Contains(raw, "旧消息") || strings.Contains(raw, "direct-test") || strings.Contains(raw, "temp-private") || strings.Contains(raw, "/approve") {
		t.Fatal("unsafe export")
	}
}
func TestM5MissingDatabase(t *testing.T) {
	d := configDir(t)
	if _, e := m5cli(t, d, "", "check-release"); e == nil {
		t.Fatal("did not catch missing database")
	}
}
func TestM5UnrelatedBinary(t *testing.T) {
	d := configDir(t)
	must(os.Mkdir(d+"/bin", 0700))
	bin := d + "/bin/lite-agent"
	save(bin, []byte("pre-existing"))
	if _, e := m5cli(t, d, "y\n", "uninstall"); e == nil || read(bin) != "pre-existing" {
		t.Fatal("uninstalled unmanaged binary")
	}
}
func TestM5GuidedTelegram(t *testing.T) {
	// Run setup on a fresh machine, then repeat against a portable restore.
	for _, restored := range []bool{false, true} {
		t.Run(fmt.Sprint(restored), func(t *testing.T) { guidedTelegram(t, restored) })
	}
}
func guidedTelegram(t *testing.T, restored bool) {
	d := t.TempDir() + "/source"
	if restored {
		old := open(t.TempDir() + "/original")
		r := binding{Kind: "tg", Account: "123", Owner: "789"}.route()
		old.put("session:"+r, "11")
		old.put("policy:"+r, "strict")
		old.finishTurn(r+"/11", r, "", 0, "", []msg{{Role: "user", Content: "last query"}, {Role: "assistant", Content: "last answer"}})
		old.schedule(r, "daily 07:10 喝水", time.Now())
		save(old.ws+"SOUL.md", []byte("old personality"))
		pkg := t.TempDir() + "/move"
		old.exportMove(pkg)
		must(old.db.Close())
		must(os.Mkdir(d, 0700))
		restoreMove(d, pkg)
	}
	a := open(d)
	defer a.db.Close()
	t.Setenv("LITE_M5_MODEL", "")
	oldInput, oldOut := input, os.Stdout
	rd, wr, e := os.Pipe()
	must(e)
	defer rd.Close()
	defer wr.Close()
	defer func() { input = oldInput; os.Stdout = oldOut }()
	os.Stdout = wr
	input = bufio.NewReader(strings.NewReader("https://guided.invalid/v1\nexample\nLITE_M5_MODEL\nmodel-fixture\ny\n\ny\ntg-fixture\ny\n2\n"))
	calls, sent := 0, 0
	screen := bufio.NewReader(rd)
	a.http.Transport = wire(func(q *http.Request) string {
		switch q.URL.Host {
		case "guided.invalid":
			if q.URL.Path != "/v1/chat/completions" || q.Header.Get("Authorization") != "Bearer model-fixture" {
				t.Fatal("wrong model")
			}
			calls++
			return `{"choices":[{"message":{"role":"assistant","content":"first reply"}}]}`
		case "api.telegram.org":
			switch q.URL.Path {
			case "/bottg-fixture/getMe":
				return `{"ok":true,"result":{"id":123,"username":"fixture"}}`
			case "/bottg-fixture/getUpdates":
				for {
					s, e := screen.ReadString('\n')
					must(e)
					if strings.Contains(s, "model-fixture") || strings.Contains(s, "tg-fixture") {
						t.Fatal("credential echoed")
					}
					if _, code, ok := strings.Cut(s, "/pair "); ok {
						return fmt.Sprintf(`{"ok":true,"result":[{"update_id":1,"message":{"from":{"id":789},"chat":{"type":"private","id":789},"text":"/pair %s"}},{"update_id":2,"message":{"from":{"id":789},"chat":{"type":"private","id":789},"text":"hello"}}]}`, strings.TrimSpace(code))
					}
				}
			case "/bottg-fixture/sendMessage":
				sent++
				return `{"ok":true,"result":{"message_id":1234}}`
			case "/bottg-fixture/sendChatAction":
				return `{"ok":true}`
			}
		}
		t.Errorf("unexpected request")
		return ""
	})
	if cmd := a.install(); cmd != "serve" {
		t.Fatal(cmd)
	}
	b := a.load("tg")
	if b.Owner != "789" || b.Token != "tg-fixture" || strings.Contains(read(a.dir+"config.yaml"), "model-fixture") {
		t.Fatal("binding")
	}
	if restored {
		r := b.route()
		if a.get("policy:"+r) != "strict" || a.get("session:"+r) != "11" || a.history(r + "/11")[0].Content != "last query" || read(a.ws+"SOUL.md") != "old personality" || a.num("select count(*) from timers where route=?", r) != 1 {
			t.Fatal("wrong restored route")
		}
	}
	a.drain(b)
	if calls != 2 || sent != 1 || a.num("select count(*) from events where state='sent' and answer='first reply'") != 1 {
		t.Fatal(calls, sent)
	}
}
