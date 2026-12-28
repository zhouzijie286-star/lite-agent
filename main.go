package main

import (
	"fmt"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	defer func() {
		if e := recover(); e != nil {
			if note, ok := e.(localIssue); ok {
				failLocal(string(note))
			}
			if ce, ok := e.(configError); ok {
				fmt.Fprintln(os.Stderr, ce)
				os.Exit(1)
			}
			fmt.Fprintln(os.Stderr, "操作中止，请检查输入、私有目录权限、网络或重新运行设置。未输出敏感详情。")
			os.Exit(1)
		}
	}()
	unix.Umask(0077)
	if len(os.Args) == 2 && os.Args[1] == "file-worker" {
		workerFile()
		return
	}
	dir := os.Getenv("LITE_HOME")
	if dir == "" {
		home, e := os.UserHomeDir()
		must(e)
		dir = home + "/.lite-agent"
	}
	dir, err := filepath.Abs(dir)
	must(err)
	if dir == "/" || strings.ContainsAny(dir, "?\x00") {
		panic("unsafe home")
	}
	must(os.MkdirAll(dir, 0700))
	lock, e := os.Open(dir)
	must(e)
	defer lock.Close()
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		failLocal("此目录已有运行实例，请先停止。")
	}
	st, e := lock.Stat()
	must(e)
	actual, e := os.Lstat(dir)
	must(e)
	if !actual.IsDir() || !os.SameFile(st, actual) || st.Mode().Perm()&077 != 0 {
		failLocal("目录已切换或权限不安全，请检查私有目录（0700）后重试。")
	}
	cmd := strings.Join(os.Args[1:], " ")
	if cmd == "menu" {
		cmd = localMenu(dir)
	}
	if manage(dir, cmd) {
		return
	}
	if cmd == "check-release" {
		requireDB(dir)
	}
	a := open(dir)
	defer a.db.Close()
	if cmd == "install" {
		cmd = a.install()
		if cmd == "quit" {
			return
		}
	} else if (cmd == "chat" || cmd == "" || cmd == "serve") && a.cfg.Default != "" && term.IsTerminal(0) {
		a.promptKey()
	}
	switch cmd {
	case "check-release":
		requireLocal(a.cfg.Default != "", "缺少配置")
		must(checkDB(a.db))
		for _, k := range []string{"tg", "wx"} {
			if a.get("binding:"+k) != "" {
				requireLocal(a.load(k).Token != "", "渠道凭据缺失")
			}
		}
		must(a.db.Close())
		fmt.Println("lite-agent-ready-v1")
		return
	case "setup":
		a.setup()
		return
	case "bind tg", "bind wx":
		a.bind(cmd[5:])
		return
	case "doctor":
		fmt.Println(a.doctor("local"))
		return
	case "status":
		fmt.Println("模型", a.cfg.Default)
		for _, k := range []string{"tg", "wx"} {
			fmt.Println(k, "已配置", a.load(k).Token != "", "上次轮询", a.get("health:"+k))
		}
		rows, e := a.db.Query("select id,state from events where state not in ('sent') order by id desc limit 20")
		must(e)
		defer rows.Close()
		for rows.Next() {
			var id int
			var s string
			must(rows.Scan(&id, &s))
			fmt.Println(id, s)
		}
		must(rows.Err())
		return
	case "", "chat", "serve":
	default:
		fmt.Println("menu | install | diagnose | repair | export | restore | trust | upgrade | rollback | uninstall | chat | setup | bind tg | bind wx | serve | status | doctor")
		return
	}
	if a.cfg.Default == "" {
		a.setup()
	}
	if cmd == "serve" {
		a.serve()
		return
	}
	a.notices.Store("local", func(note string) { fmt.Println(note) })
	done := make(chan struct{}, 1)
	done <- struct{}{}
	fmt.Println("当前模型", a.profile("local").Alias, "输入 /help，/exit 退出")
	for {
		fmt.Print("你：")
		line, e := input.ReadString(10)
		if e != nil {
			<-done
			return
		}
		text := strings.TrimSpace(line)
		if text == "/exit" {
			a.task("local", "/stop")
			<-done
			return
		}
		if text != "" {
			if control(text) || navigation(text) {
				fmt.Println(a.reply("local", text))
				continue
			}
			select {
			case <-done:
				go func(s string) { fmt.Println(a.reply("local", s)); done <- struct{}{} }(text)
			default:
				fmt.Println("忙，请用 /steer 或 /stop")
			}
		}
	}
}
