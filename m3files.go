package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"strings"
	"syscall"
	"time"
)

func (j *run) approvalNotice(note, ticket string) bool {
	if j.channel.Kind != "tg" {
		j.notify(note)
		return true
	}
	var markup any
	if ticket != "" {
		markup = keyboard([]button{{"批准", "/approve " + ticket}, {"拒绝", "/deny " + ticket}})
	}
	state, _ := j.a.send(j.channel, note, "", markup)
	return state == "sent"
}
func (j *run) approve(name string, x arguments, version string) bool {
	j.approval.Lock()
	defer j.approval.Unlock()
	if j.notify == nil {
		return false
	}
	code := randomID()[:18]
	ch := make(chan bool, 1)
	note := "/approve " + code + " 或 /deny " + code + "\n任务 " + j.id[:8] + " " + name + " 版本 " + version + "\n" + string(encode(x))
	note = j.redact(note)
	if r := []rune(note); len(r) > 3500 {
		for i := 0; i < len(r); i += 3200 {
			if j.ctx.Err() != nil {
				return false
			}
			if !j.approvalNotice(fmt.Sprintf("审批预览 · %d/%d · %s", i/3200+1, (len(r)+3199)/3200, j.redact(string(r[i:min(i+3200, len(r))]))), "") {
				return false
			}
		}
		note = "/approve " + code + " 或 /deny " + code + "\n请核对上方完整预览：" + name + " " + version
	}
	j.mu.Lock()
	if j.ctx.Err() != nil || len(j.steer) != 0 {
		j.mu.Unlock()
		return false
	}
	j.phase = "等待批准 " + name
	j.ticket = code
	j.decision = ch
	j.deadline = time.Now().Add(2 * time.Minute)
	j.mu.Unlock()
	defer func() { j.mu.Lock(); j.ticket = ""; j.phase = "运行"; j.mu.Unlock() }()
	if !j.approvalNotice(j.redact(note), code) {
		return false
	}
	select {
	case ok := <-ch:
		return ok && j.ctx.Err() == nil
	case <-j.ctx.Done():
	case <-time.After(2 * time.Minute):
	}
	return false
}
func (j *run) effect(name string, fn func() (string, error)) (string, error) {
	a := j.a
	j.mu.Lock()
	if j.ctx.Err() != nil || len(j.steer) > 0 {
		j.mu.Unlock()
		return "已取消", nil
	}
	id := randomID()
	a.exec("insert into effects values(?,?,?,'started',?)", id, j.route, j.event, name)
	j.mu.Unlock()
	if j.ctx.Err() != nil {
		return "", j.ctx.Err()
	}
	s, e := fn()
	state := "done"
	if e != nil {
		state = "unknown"
		if e == errBackup || e == errWrite {
			state = "failed"
		}
	}
	a.exec("update effects set state=? where id=?", state, id)
	return s, e
}
func fileVersion(r *os.Root, p string) (string, error) {
	f, e := regular(r, p)
	if errors.Is(e, fs.ErrNotExist) {
		return "新建", nil
	}
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	_, e = io.Copy(h, f)
	return fmt.Sprintf("%x", h.Sum(nil)), e
}
func regular(r *os.Root, p string) (*os.File, error) {
	f, e := r.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, e
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		f.Close()
		return nil, fs.ErrPermission
	}
	return f, nil
}
func fixedName(a *app, p string) string {
	for _, k := range order {
		f := k + ".md"
		if p == f || p == "workspace/"+f || p == a.ws+f {
			return f
		}
	}
	return ""
}

var errBackup = errors.New("备份失败，未修改原文件")
var errWrite = errors.New("文件写入失败，请检查存储空间和目录权限")

func (j *run) fixed(name, old, next string) (string, error) {
	a := j.a
	path := a.ws + name
	if fixedName(a, name) == "" {
		return "拒绝：无此注入文件", nil
	}
	if old == next {
		return "无变更", nil
	}
	if !j.approve("固定注入文件变更", arguments{Path: name, Text: "原文：\n" + old + "\n替换为：\n" + next}, fmt.Sprintf("%x", sha256.Sum256([]byte(old)))) {
		return "拒绝：未批准变更", nil
	}
	a.writes.Lock()
	defer a.writes.Unlock()
	if read(path) != old {
		return "版本冲突，未覆盖", nil
	}
	return j.effect("注入文件变更", func() (string, error) {
		if name == "MEMORY.md" {
			return a.editMemory(old, next)
		}
		if saveAtomic(a.dir+"backups/"+name+".bak-"+time.Now().Format("2006-01-02")+"-"+randomID(), []byte(old)) != nil {
			return "", errBackup
		}
		if saveAtomic(path, []byte(next)) != nil {
			return "", errWrite
		}
		return "已写入", nil
	})
}
func (j *run) strictOK(name string, x arguments) bool {
	return j.a.get("policy:"+j.route) != "strict" || j.approve("严格模式 "+name, x, "仅本次")
}
func (j *run) noteVersion(x *arguments) {
	key := x.Path
	target := key
	base := j.a.workDir()
	if !filepath.IsAbs(target) {
		target = filepath.Join(base, target)
	}
	if workerAccount() == "root" {
		base = "/"
		target = strings.TrimPrefix(filepath.Clean(target), "/")
	}
	root, e := os.OpenRoot(base)
	if e != nil {
		return
	}
	seen, e := fileVersion(root, target)
	root.Close()
	if e != nil {
		return
	}
	if x.Seen == nil {
		x.Seen = map[string]string{}
	}
	x.Seen[key] = seen
}
func (j *run) file(name string, x arguments) (string, error) {
	a := j.a
	if f := fixedName(a, x.Path); f != "" {
		if name == "read" && !j.strictOK(name, x) {
			return "拒绝：未批准", nil
		}
		if name == "read" {
			return read(a.ws + f), nil
		}
		if name == "write" {
			return j.fixed(f, read(a.ws+f), x.Text)
		}
		return "拒绝：固定文件请用 write", nil
	}
	if name == "move" && fixedName(a, x.Text) != "" {
		return "拒绝：目标为固定文件", nil
	}
	if strings.HasPrefix(x.Path, "workspace/memory/") && fs.ValidPath(x.Path) && filepath.Dir(x.Path) == "workspace/memory" && strings.HasSuffix(x.Path, ".md") {
		if !j.strictOK(name, x) {
			return "拒绝：未批准", nil
		}
		p := a.dir + x.Path
		switch name {
		case "read":
			return read(p), nil
		case "write":
			a.mu.Lock()
			defer a.mu.Unlock()
			return j.effect("diary", func() (string, error) {
				if saveAtomic(p, []byte(x.Text)) != nil {
					return "", errWrite
				}
				return "已写入", nil
			})
		}
	}
	if name == "write" || name == "mkdir" {
		j.noteVersion(&x)
	}
	if j.a.get("policy:"+j.route) == "strict" && !j.approve("严格模式 "+name, x, "仅本次") {
		return "拒绝：未批准", nil
	}
	if workerAccount() == "root" {
		skillPath := func(p string) string {
			if fs.ValidPath(p) && (p == "workspace/skills" || strings.HasPrefix(p, "workspace/skills/")) {
				return filepath.Join(a.dir, p)
			}
			return p
		}
		x.Path = skillPath(x.Path)
		if name == "move" {
			x.Text = skillPath(x.Text)
		}
		paths := []string{x.Path}
		if name == "move" {
			paths = append(paths, x.Text)
		}
		for _, p := range paths {
			v := p
			if !filepath.IsAbs(v) {
				v = filepath.Join(a.workDir(), v)
			}
			v = resolved(v)
			if a.private(v) {
				return "拒绝：内部状态或凭据", nil
			}
			if name != "read" && name != "list" && sensitive(v) && j.a.get("policy:"+j.route) != "strict" && !j.approve("危险文件操作 "+name, x, v) {
				return "拒绝：未批准", nil
			}
		}
	}
	if name == "write" || name == "mkdir" || name == "delete" || name == "move" {
		a.writes.Lock()
		defer a.writes.Unlock()
		return j.effect(name, func() (string, error) { return j.doFile(name, x) })
	}
	return j.doFile(name, x)
}
func (j *run) doFile(name string, x arguments) (string, error) {
	nameOfWorker := workerAccount()
	if nameOfWorker == "root" {
		return localFile(j.a.workDir(), name, x, true)
	}
	if nameOfWorker != "" && os.Geteuid() == 0 {
		bin, e := os.Executable()
		if e != nil {
			return "", e
		}
		cmd, e := j.a.worker(j.ctx, bin, "file-worker")
		if e != nil {
			return "", e
		}
		cmd.Stdin = bytes.NewReader(encode(fileRequest{name, x}))
		out, e := cmd.Output()
		if e != nil {
			return "文件操作失败，请检查执行账号权限和路径", nil
		}
		return string(out), nil
	}
	return localFile(j.a.workDir(), name, x, false)
}

type fileRequest struct {
	Name string
	X    arguments
}

func workerFile() {
	if os.Geteuid() == 0 {
		os.Exit(1)
	}
	var req fileRequest
	must(json.NewDecoder(os.Stdin).Decode(&req))
	base, e := os.Getwd()
	must(e)
	v, e := localFile(base, req.Name, req.X, true)
	must(e)
	fmt.Print(v)
}
func localFile(base, name string, x arguments, absolute bool) (string, error) {
	if absolute {
		key := x.Path
		raw := key
		if !filepath.IsAbs(raw) {
			raw = filepath.Join(base, raw)
		}
		raw = strings.TrimPrefix(filepath.Clean(raw), "/")
		x.Path = raw
		if seen, ok := x.Seen[key]; ok {
			x.Seen = map[string]string{x.Path: seen}
		}
		if x.Path == "" {
			x.Path = "."
		}
		if name == "move" {
			if !filepath.IsAbs(x.Text) {
				x.Text = filepath.Join(base, x.Text)
			}
			x.Text = strings.TrimPrefix(filepath.Clean(x.Text), "/")
		}
		base = "/"
	}
	const denied = "拒绝：路径、工具或授权无效"
	p := x.Path
	if !fs.ValidPath(p) || strings.ContainsAny(p, "\x00\r\n") || p == "." && name != "list" || x.Offset < 0 {
		return denied, nil
	}

	st, e := os.Lstat(base)
	if e != nil || !st.IsDir() {
		return denied, nil
	}
	r, e := os.OpenRoot(base)
	if e != nil {
		return denied, nil
	}
	defer r.Close()
	switch name {
	case "list":
		d, e := fs.ReadDir(r.FS(), p)
		if e != nil {
			return denied, nil
		}
		var names []string
		for _, it := range d {
			names = append(names, it.Name())
		}
		return string(encode(names)), nil
	case "read":
		f, e := regular(r, p)
		if e != nil {
			return denied, nil
		}
		defer f.Close()
		if _, e = f.Seek(int64(x.Offset), 0); e != nil {
			return denied, nil
		}
		b, e := io.ReadAll(io.LimitReader(f, 16384))
		if e != nil {
			return denied, nil
		}
		return fmt.Sprintf("下一字节 %d\n%s", x.Offset+len(b), b), nil
	case "delete":
		if e := r.Remove(p); e != nil {
			return denied, nil
		}
		return "已删除", nil
	case "move":
		if !fs.ValidPath(x.Text) {
			return denied, nil
		}
		if _, e := r.Lstat(x.Text); !os.IsNotExist(e) {
			return "目标冲突，未覆盖", nil
		}
		if e := r.Rename(p, x.Text); e != nil {
			return denied, nil
		}
		return "已移动", nil
	case "write", "mkdir":
		v, e := fileVersion(r, p)
		if e != nil {
			return denied, nil
		}
		if seen, ok := x.Seen[p]; ok && seen != v {
			return "版本冲突，未覆盖", nil
		}
		again, e := fileVersion(r, p)
		if e != nil || again != v {
			return "版本冲突，未覆盖", nil
		}
		return func() (string, error) {
			if name == "mkdir" {
				return "目录已创建", r.Mkdir(p, 0700)
			}
			tmp := filepath.Join(filepath.Dir(p), ".draft-"+randomID())
			f, e := r.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				return "", e
			}
			defer r.Remove(tmp)
			if v != "新建" {
				st, err := r.Lstat(p)
				if err != nil || !st.Mode().IsRegular() {
					f.Close()
					return denied, nil
				}
				if os.Geteuid() == 0 {
					stat := st.Sys().(*syscall.Stat_t)
					if e = f.Chown(int(stat.Uid), int(stat.Gid)); e != nil {
						f.Close()
						return denied, nil
					}
				}
				if e = f.Chmod(st.Mode().Perm()); e != nil {
					f.Close()
					return denied, nil
				}
			}
			_, e = f.WriteString(x.Text)
			if e == nil {
				e = f.Sync()
			}
			ce := f.Close()
			if e == nil {
				e = ce
			}
			if e != nil {
				return "", e
			}
			if actual, e := fileVersion(r, p); e != nil || actual != v {
				return "版本冲突，未覆盖", nil
			}
			if v == "新建" {
				e = r.Link(tmp, p)
			} else {
				e = r.Rename(tmp, p)
			}
			if e != nil {
				return "", fmt.Errorf("写入失败，需核实")
			}
			return "已写入", nil
		}()
	}
	return denied, nil
}
func resolved(p string) string {
	p = filepath.Clean(p)
	if v, e := filepath.EvalSymlinks(p); e == nil {
		return v
	}
	if v, e := filepath.EvalSymlinks(filepath.Dir(p)); e == nil {
		return filepath.Join(v, filepath.Base(p))
	}
	return p
}
func under(p, dir string) bool {
	dir = filepath.Clean(dir)
	return p == dir || strings.HasPrefix(p, dir+"/")
}
func (a *app) private(p string) bool {
	if strings.HasPrefix(p, filepath.Clean(resolved(a.dir))+".bak-") {
		return true
	}
	if instancePath.MatchString(p) {
		return true
	}
	for _, d := range []string{"/proc", "/sys", "/dev", "/run/credentials", "/root/.ssh", "/etc/shadow", "/etc/gshadow"} {
		if under(p, d) {
			return true
		}
	}
	return under(p, resolved(a.dir)) && !under(p, resolved(a.workDir())) && !under(p, resolved(a.ws+"skills"))
}
func sensitive(p string) bool {
	return under(p, "/etc/ssh") || under(p, "/etc/sudoers.d") || p == "/etc/passwd" || p == "/etc/sudoers" || p == "/etc/fstab" || under(p, "/boot")
}
