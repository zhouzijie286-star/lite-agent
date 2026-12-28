package main

import (
	"crypto/sha256"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strings"
)

func (p profile) credential() string {
	if p.transientKey != "" {
		return p.transientKey
	}
	return os.Getenv(p.KeyEnv)
}
func (a *app) promptKey() {
	p := a.cfg.Models[a.cfg.Default]
	if p.hasKey() {
		return
	}
	key := secret("未设置 " + p.KeyEnv + "。输入模型密钥（仅本进程有效，回车跳过）：")
	for name, m := range a.cfg.Models {
		if m.Provider == p.Provider {
			m.transientKey = key
			a.cfg.Models[name] = m
		}
	}
}
func markInstalled(dir string, raw []byte) {
	save(dir+"/bin/installed.sha256", []byte(fmt.Sprintf("%x", sha256.Sum256(raw))))
}
func verifyInstalled(dir string) {
	must(privateBin(dir))
	bin := dir + "/bin/lite-agent"
	raw := readBounded(bin, 128<<20)
	requireLocal(read(dir+"/bin/installed.sha256") == fmt.Sprintf("%x", sha256.Sum256(raw)), "不是由本向导安装的程序或文件已改变，未操作。")
}
func privateBin(dir string) error {
	st, e := os.Lstat(filepath.Join(dir, "bin"))
	if e != nil {
		return e
	}
	if !st.IsDir() || st.Mode().Perm()&077 != 0 {
		return os.ErrPermission
	}
	return nil
}
func syncDir(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func newFile(tmp, dst string) error {
	if e := unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE); e != nil {
		return e
	}
	return syncDir(filepath.Dir(dst))
}
func (a *app) install() string {
	dir := filepath.Clean(a.dir)
	bin := dir + "/bin/lite-agent"
	fmt.Println("安装到", bin, "。只供当前账号使用，不开入站端口。")
	if os.Geteuid() == 0 {
		fmt.Println("注意：当前为 root。未指定 LITE_WORKER 时 Shell 也有 root 权限。")
	}
	must(os.MkdirAll(filepath.Dir(bin), 0700))
	must(privateBin(dir))
	if st, e := os.Lstat(bin); os.IsNotExist(e) {
		raw, e := os.ReadFile("/proc/self/exe")
		must(e)
		tmp := bin + "." + randomID()
		defer os.Remove(tmp)
		save(tmp, raw)
		must(os.Chmod(tmp, 0700))
		markInstalled(dir, raw)
		must(newFile(tmp, bin))
	} else {
		must(e)
		if !st.Mode().IsRegular() {
			panic("bin")
		}
		verifyInstalled(dir)
		fmt.Println("保留已安装程序，更新请使用签名升级。")
	}
	fmt.Println("对话、人格、偏好和历史会发送到所选模型。")
	a.ensureConfig()
	a.promptKey()
	p := a.cfg.Models[a.cfg.Default]
	if p.hasKey() && ask("向 "+p.Endpoint+" 发一次验证请求，可能计费。输入 y 同意：") == "y" {
		if s, ok := a.model([]msg{{Role: "user", Content: "只回复 OK"}}); !ok {
			fmt.Println(s, "可用 menu 修复配置。")
			panic("verify")
		}
		fmt.Println("模型验证通过。")
	} else {
		fmt.Println("未验证模型。")
	}
	a.welcome()
	if ask("现在绑定 Telegram？需要独立 Bot，输入 y 继续：") == "y" {
		a.bind("tg")
	}
	fmt.Println("安装完成。下次运行", bin, "menu")
	if !p.hasKey() {
		fmt.Println("聊天前请设置", p.KeyEnv, "或在交互终端输入密钥。")
	}
	switch ask("1 本地聊天（可能计费）  2 前台接收 Telegram 消息（可能计费）  0 退出：") {
	case "1":
		return "chat"
	case "2":
		if strings.TrimSpace(a.load("tg").Token) == "" {
			fmt.Println("请先在菜单中绑定 Telegram。")
			return "quit"
		}
		return "serve"
	}
	return "quit"
}
