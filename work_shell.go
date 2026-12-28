package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Mistake prevention only. A host root shell is not an isolation boundary.
var dangerous = regexp.MustCompile(`(?i)(\brm\b[^;|\n&]*\s(--recursive|-[a-z]*r[a-z]*)\b|\b(rmdir|mkfs(\.[a-z0-9]+)?|wipefs|shred|reboot|poweroff|shutdown|halt|fdisk|parted|blkdiscard)\b|\b(dd\s+.*of=|git\s+(clean\s+-|reset\s+--hard)|drop\s+(database|table|schema)|truncate\s+table|find\b.*-delete|chmod\s+(-r\s+)?777|systemctl\s+(stop|disable|mask)\s+ssh)|/etc/ssh/sshd_config|>\s*/dev/(sd|vd|nvme)|:\(\)\s*\{)`)

// Only an omitted setting inherits root mode. A broken explicit override
// must never silently turn a restricted worker into a root worker.
func workerAccount() string {
	name, configured := os.LookupEnv("LITE_WORKER")
	if !configured && os.Geteuid() == 0 {
		return "root"
	}
	return name
}

func (a *app) workDir() string {
	if d := os.Getenv("LITE_WORK"); d != "" {
		return d
	}
	return a.dir + "work"
}

type capture struct {
	buf       bytes.Buffer
	left      int
	truncated bool
}

func (c *capture) Write(p []byte) (int, error) {
	n := min(len(p), c.left)
	c.buf.Write(p[:n])
	c.left -= n
	if n < len(p) {
		c.truncated = true
	}
	return len(p), nil
}
func (a *app) worker(ctx context.Context, bin string, args ...string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = a.workDir()
	cmd.Env = []string{"LANG=C.UTF-8", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=" + cmd.Dir, "TMPDIR=" + cmd.Dir}
	attr := &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.SysProcAttr = attr
	if name := workerAccount(); os.Geteuid() == 0 && name != "root" {
		u, e := user.Lookup(name)
		if e != nil {
			return nil, fmt.Errorf("未配置独立执行账号")
		}
		uid, e1 := strconv.ParseUint(u.Uid, 10, 32)
		gid, e2 := strconv.ParseUint(u.Gid, 10, 32)
		if uid == 0 || gid == 0 || e1 != nil || e2 != nil {
			return nil, fmt.Errorf("非法执行账号")
		}
		attr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{}}
	}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}
func (j *run) terminal(x arguments) (string, error) {
	line := strings.TrimSpace(x.Text)
	if line == "" || strings.ContainsRune(line, 0) {
		return "拒绝：无效命令", nil
	}
	if catastrophic.MatchString(line) {
		return "拒绝：极端破坏操作", nil
	}
	if protected.MatchString(line) {
		return "拒绝：请用 read/write 访问固定文件，禁止访问服务凭据", nil
	}
	if j.a.get("policy:"+j.route) == "strict" {
		if !j.approve("严格模式命令", arguments{Text: line}, "仅本次") {
			return "拒绝：未批准", nil
		}
	} else if dangerous.MatchString(line) && !j.approve("危险命令", arguments{Text: line}, "仅本次") {
		return "拒绝：未批准危险命令", nil
	}
	cmd, e := j.a.worker(j.ctx, "/bin/sh", "-c", line)
	if e != nil {
		return e.Error(), nil
	}
	return j.effect("terminal", func() (string, error) {
		out := &capture{left: max(1, j.p.CaptureBytes)}
		cmd.Stdout = out
		cmd.Stderr = out
		err := cmd.Run()
		if j.ctx.Err() != nil {
			return "", j.ctx.Err()
		}
		if err != nil && cmd.ProcessState == nil {
			return "无法启动执行进程：" + err.Error(), nil
		}
		s := fmt.Sprintf("exit=%d\n%s", cmd.ProcessState.ExitCode(), out.buf.String())
		if out.truncated {
			s += "\n输出过长，请重定向到工作文件分段读取"
		}
		return j.redact(s), nil
	})
}

var catastrophic = regexp.MustCompile(`(?i)(\brm\s+(-\S+\s+)+/(\*)?([\s;&|]|$)|\b(mkfs(\.\w+)?|wipefs|blkdiscard)\b[^;\n]*/dev/|\bdd\s+[^;\n]*of=/dev/(sd|vd|nvme)|:\(\)\s*\{)`)

const instanceSuffix = `(-[a-zA-Z0-9_.-]+)?`
const authDir = `/run/lite` + instanceSuffix + `-auth`
const appName = `lite-agent` + instanceSuffix

var instancePath = regexp.MustCompile(`^(` + authDir + `|/opt/` + appName + `|/etc/systemd/system/` + appName + `\.service)(/|$)`)
var protected = regexp.MustCompile(`(?i)(\b(AGENTS|SOUL|USER|TOOLS|IDENTITY|MEMORY)\.md\b|` + authDir + `|/run/credentials|/var/lib/(private/)?` + appName + `/(secrets|data|backups)|/etc/(shadow|gshadow)|/root/\.ssh/)`)

func (j *run) redact(s string) string {
	keys := []string{j.a.load("tg").Token, j.a.load("wx").Token}
	for _, p := range j.a.cfg.Models {
		keys = append(keys, p.credential())
	}
	for _, k := range keys {
		if len(k) >= 6 {
			s = strings.ReplaceAll(s, k, "[已隐藏]")
		}
	}
	return s
}

var skillName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func (j *run) skill(name string) (string, error) {
	if !skillName.MatchString(name) {
		return "拒绝：无效技能名", nil
	}
	root, e := os.OpenRoot(filepath.Join(j.a.ws, "skills"))
	if e != nil {
		return "无技能目录", nil
	}
	defer root.Close()
	f, e := regular(root, name+"/run.sh")
	if e != nil {
		return "没有可运行的 run.sh", nil
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 120001))
	if e != nil || len(b) > 120000 {
		return "脚本过大或无效", nil
	}
	return j.terminal(arguments{Text: string(b)})
}
func (a *app) doctor(route string) string {
	j := a.newRun(route)
	defer j.cancel()
	cmd, e := a.worker(j.ctx, "/bin/sh", "-c", `printf 'Shell UID=%s ' "$(id -u)"; uname -a | cut -d' ' -f1; date -u +%FT%TZ`)
	if e != nil {
		return e.Error()
	}
	out, e := cmd.Output()
	if e != nil {
		return "Shell 自检失败"
	}
	return fmt.Sprintf("Agent UID=%d · %s", os.Geteuid(), strings.TrimSpace(string(out)))
}
