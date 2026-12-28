package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func requireDB(dir string) {
	st, e := os.Lstat(dir + "/data/state.db")
	requireLocal(e == nil && st.Mode().IsRegular() && st.Size() > 0, "缺少原数据库，拒绝升级。")
}

const publisher = "/bin/publisher.ed25519"

func pinKey(dir string) {
	must(privateBin(dir))
	path := dir + publisher
	_, err := os.Lstat(path)
	requireLocal(os.IsNotExist(err), "已有固定公钥，拒绝替换。")
	key, e := hex.DecodeString(ask("请从独立可信渠道核对并输入发布者 Ed25519 公钥（64 位十六进制）："))
	requireLocal(e == nil && len(key) == ed25519.PublicKeySize, "发布公钥格式错误。")
	fmt.Printf("公钥指纹 SHA-256：%x\n", sha256.Sum256(key))
	if ask("此发布者将能以当前账号执行程序。确认信任？输入 y：") != "y" {
		return
	}
	tmp := path + "." + randomID()
	defer os.Remove(tmp)
	save(tmp, key)
	must(newFile(tmp, path))
	fmt.Println("已固定发布公钥。")
}
func readBounded(path string, n int64) []byte {
	f, e := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	must(e)
	defer f.Close()
	st, e := f.Stat()
	must(e)
	requireLocal(st.Mode().IsRegular() && st.Size() <= n, "文件类型或大小不合要求。")
	raw, e := io.ReadAll(io.LimitReader(f, n+1))
	must(e)
	requireLocal(int64(len(raw)) <= n, "文件超限")
	return raw
}
func ownerDir(path string) os.FileInfo {
	st, e := os.Lstat(path)
	must(e)
	requireLocal(st.IsDir() && st.Mode().Perm()&077 == 0 && st.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()), "需要当前账号专属的私有目录。")
	return st
}
func lockOther(path string) *os.File {
	st := ownerDir(path)
	f, e := os.Open(path)
	must(e)
	e = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	info, err := f.Stat()
	if e != nil || err != nil || !os.SameFile(info, st) {
		f.Close()
		panic(localIssue("备份正在使用或已改变。"))
	}
	return f
}

// Do not follow links or change ownership on a mixed-user installation.
func cloneHome(src, dst string) error {
	root, e := os.OpenRoot(src)
	if e != nil {
		return e
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		st, e := d.Info()
		if e != nil {
			return e
		}
		if st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return os.ErrPermission
		}
		target := filepath.Join(dst, path)
		if st.IsDir() {
			return os.Mkdir(target, 0700)
		}
		if !st.Mode().IsRegular() {
			return os.ErrPermission
		}
		from, e := regular(root, path)
		if e != nil {
			return e
		}
		defer from.Close()
		to, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, st.Mode().Perm()&0700)
		if e != nil {
			return e
		}
		defer to.Close()
		n, e := io.Copy(to, from)
		if e != nil {
			return e
		}
		if n != st.Size() {
			return io.ErrUnexpectedEOF
		}
		if e = to.Sync(); e != nil {
			return e
		}
		return to.Close()
	})
}

type oldHome struct {
	ID     string
	Inode  uint64
	Digest string
}

func (o oldHome) path(dir string) string { return dir + ".bak-" + o.ID }
func upgrade(dir string) {
	requireDB(dir)
	verifyInstalled(dir)
	must(privateBin(dir))
	st := ownerDir(dir)
	oldBin := dir + "/bin/lite-agent"
	original := readBounded(oldBin, 128<<20)
	key := readBounded(dir+publisher, 32)
	requireLocal(len(key) == 32, "请先固定公钥。")
	file := ask("本地新版程序路径（同目录需要同名 .sig）：")
	raw := readBounded(file, 128<<20)
	sig := readBounded(file+".sig", 64)
	requireLocal(ed25519.Verify(key, raw, sig), "签名无效，未执行或替换程序。")
	fmt.Printf("签名通过，程序 SHA-256：%x\n", sha256.Sum256(raw))
	if ask("离线复制整套目录并运行新版迁移检查，成功后切换。输入 y：") != "y" {
		return
	}
	prev := oldHome{time.Now().Format("20060102") + "-upgrade-" + randomID(), st.Sys().(*syscall.Stat_t).Ino, fmt.Sprintf("%x", sha256.Sum256(original))}
	stage := prev.path(dir)
	must(os.Mkdir(stage, 0700))
	// The staging path becomes the ONLY intact rollback copy at commit. Never remove it on a post-rename error.
	discard := true
	defer func() {
		if discard {
			os.RemoveAll(stage)
		}
	}()
	requireLocal(cloneHome(dir, stage) == nil, "复制失败，请检查空间、文件所有者和链接。旧版未变。")
	bin := stage + "/bin/lite-agent"
	save(bin, raw)
	markInstalled(stage, raw)
	must(os.Chmod(bin, 0700))
	save(stage+"/bin/previous.json", encode(prev))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, bin, "check-release")
	c.Dir = stage
	c.Env = []string{"LITE_HOME=" + stage, "HOME=" + stage, "PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	var res capture
	res.left = 256
	c.Stdout = &res
	requireLocal(c.Run() == nil && !res.truncated && strings.TrimSpace(res.buf.String()) == "lite-agent-ready-v1", "迁移或自检失败，旧版程序和数据保持不变。")
	lock := lockOther(stage)
	defer lock.Close()
	must(unix.Syncfs(int(lock.Fd())))
	discard = false
	exchangeDirs(dir, stage)
	fmt.Println("升级完成。请用已安装程序重新启动。私有回滚副本：", stage)
}
func rollback(dir string) {
	must(privateBin(dir))
	var prev oldHome
	must(json.Unmarshal(readBounded(dir+"/bin/previous.json", 2048), &prev))
	requireLocal(skillName.MatchString(prev.ID) && len(prev.ID) < 80, "无效回滚记录")
	other := prev.path(dir)
	lock := lockOther(other)
	defer lock.Close()
	st, e := lock.Stat()
	must(e)
	must(privateBin(other))
	raw := readBounded(other+"/bin/lite-agent", 128<<20)
	requireLocal(st.Sys().(*syscall.Stat_t).Ino == prev.Inode && fmt.Sprintf("%x", sha256.Sum256(raw)) == prev.Digest, "备份已变更，拒绝回滚。")
	fmt.Println("恢复来源：", other)
	if ask("程序和全部数据将回到升级前，新消息与任务不会合并。请先核对定时任务和外部操作，确认输入 y：") != "y" {
		return
	}
	exchangeDirs(dir, other)
	fmt.Println("已回滚，切换前目录保留在", other)
}
