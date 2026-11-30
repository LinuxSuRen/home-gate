// Package service 提供把 home-gate 安装为 Linux systemd 服务的能力。
package service

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ErrHelp 表示用户请求查看安装子命令帮助。
var ErrHelp = errors.New("help requested")

// Options 是安装 systemd 服务所需的选项。
type Options struct {
	Name        string
	User        string
	WorkDir     string
	BinDir      string
	UnitDir     string
	Description string
	Start       bool
	CopyBinary  bool
	Force       bool
	DryRun      bool
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// DefaultOptions 返回适合直接调用 Install 的默认配置。
func DefaultOptions() (Options, error) {
	u, err := user.Current()
	username := "root"
	if err == nil && u.Username != "" {
		username = u.Username
	}
	wd, err := os.Getwd()
	if err != nil {
		return Options{}, fmt.Errorf("获取当前目录失败: %w", err)
	}
	return Options{
		Name: "home-gate", User: username, WorkDir: wd,
		BinDir: "/usr/local/bin", UnitDir: "/etc/systemd/system",
		Description: "Home Gate", Start: true, CopyBinary: true,
	}, nil
}

// ParseArgs 解析 install-service 子命令参数。
// 安装选项由本包识别，其余参数原样作为服务的启动参数传给 home-gate。
func ParseArgs(args []string) (Options, []string, error) {
	opt, err := DefaultOptions()
	if err != nil {
		return opt, nil, err
	}
	var appArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			appArgs = append(appArgs, args[i+1:]...)
			break
		}
		if a == "-h" || a == "--help" || a == "help" {
			return opt, nil, ErrHelp
		}
		if !strings.HasPrefix(a, "-") {
			appArgs = append(appArgs, a)
			continue
		}

		key := strings.TrimLeft(a, "-")
		value := ""
		hasValue := false
		if j := strings.IndexByte(key, '='); j >= 0 {
			value, hasValue, key = key[j+1:], true, key[:j]
		}

		switch key {
		case "name", "user", "workdir", "bin-dir", "unit-dir", "description":
			if !hasValue {
				if i+1 >= len(args) {
					return opt, nil, fmt.Errorf("选项 -%s 缺少参数", key)
				}
				i++
				value = args[i]
			}
			switch key {
			case "name":
				opt.Name = value
			case "user":
				opt.User = value
			case "workdir":
				opt.WorkDir = value
			case "bin-dir":
				opt.BinDir = value
			case "unit-dir":
				opt.UnitDir = value
			case "description":
				opt.Description = value
			}
		case "no-start", "start", "no-copy", "copy", "force", "dry-run":
			b := true
			if hasValue {
				b, err = strconv.ParseBool(value)
				if err != nil {
					return opt, nil, fmt.Errorf("-%s 的值 %q 不是布尔值", key, value)
				}
			}
			switch key {
			case "no-start":
				opt.Start = !b
			case "start":
				opt.Start = b
			case "no-copy":
				opt.CopyBinary = !b
			case "copy":
				opt.CopyBinary = b
			case "force":
				opt.Force = b
			case "dry-run":
				opt.DryRun = b
			}
		default:
			// 不认识的参数（如 -role、-addr）交给 home-gate 自己解析。
			appArgs = append(appArgs, a)
		}
	}
	return opt, appArgs, nil
}

// PrintUsage 打印 install-service 子命令用法。
func PrintUsage(w io.Writer) {
	_, _ = io.WriteString(w, `用法:
  home-gate install-service [安装选项] [home-gate 启动参数...]

安装选项:
  -name string        服务名，默认 home-gate
  -user string        运行用户，默认当前用户
  -workdir string     工作目录，默认当前目录
  -bin-dir string     二进制安装目录，默认 /usr/local/bin
  -unit-dir string    systemd unit 目录，默认 /etc/systemd/system
  -description string 服务描述，默认 Home Gate
  -no-start           只启用服务，不立即启动
  -no-copy            不复制二进制，直接引用当前可执行文件
  -force              覆盖已存在的 unit 文件
  -dry-run            只打印 unit 和 systemctl 命令，不写文件
  -h, -help           显示本帮助

示例:
  sudo ./home-gate install-service -name home-gate-relay \
    -role=relay -addr :7990 -register-token 1234

  sudo ./home-gate install-service -name home-gate-portal \
    -role=portal -issuer http://115.190.122.223:7990 \
    -issuer-aliases http://raspberrypi.local \
    -relay-url ws://115.190.122.223:7990/_gate/tunnel -register-token 1234
`)
}

// InstallFromArgs 是 main 调用的子命令入口。
func InstallFromArgs(args []string) error {
	opt, appArgs, err := ParseArgs(args)
	if errors.Is(err, ErrHelp) {
		PrintUsage(os.Stdout)
		return nil
	}
	if err != nil {
		return err
	}
	return Install(opt, appArgs)
}

// Install 把当前可执行文件复制为系统服务并启用。
func Install(opt Options, appArgs []string) error {
	if err := validate(&opt, appArgs); err != nil {
		return err
	}
	if !opt.DryRun && os.Geteuid() != 0 {
		return fmt.Errorf("安装系统服务需要 root 权限，请用 sudo 执行；或加 -dry-run 只预览")
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位当前可执行文件失败: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("解析可执行文件路径失败: %w", err)
	}
	binPath := exe
	if opt.CopyBinary && !opt.DryRun {
		binPath, err = copyExecutable(exe, filepath.Join(opt.BinDir, opt.Name))
		if err != nil {
			return err
		}
	}

	unit, err := RenderUnit(opt, binPath, appArgs)
	if err != nil {
		return err
	}
	unitPath := filepath.Join(opt.UnitDir, opt.Name+".service")
	if opt.DryRun {
		fmt.Printf("--- %s ---\n%s", unitPath, unit)
		fmt.Printf("\nsystemctl daemon-reload\nsystemctl enable %s.service\n", opt.Name)
		if opt.Start {
			fmt.Printf("systemctl start %s.service\n", opt.Name)
		}
		return nil
	}

	if _, err := os.Stat(unitPath); err == nil && !opt.Force {
		return fmt.Errorf("%s 已存在；如要覆盖请加 -force", unitPath)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("检查 %s 失败: %w", unitPath, err)
	}
	if err := os.MkdirAll(opt.UnitDir, 0o755); err != nil {
		return fmt.Errorf("创建 %s 失败: %w", opt.UnitDir, err)
	}
	if err := writeFileAtomic(unitPath, []byte(unit), 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", unitPath, err)
	}
	fmt.Printf("已写入 %s（可执行文件: %s）\n", unitPath, binPath)

	if err := runSystemctl("daemon-reload"); err != nil {
		return err
	}
	if err := runSystemctl("enable", opt.Name+".service"); err != nil {
		return err
	}
	if opt.Start {
		if err := runSystemctl("start", opt.Name+".service"); err != nil {
			return fmt.Errorf("服务已启用但启动失败: %w", err)
		}
	}
	fmt.Printf("完成。查看状态: systemctl status %s.service\n", opt.Name)
	return nil
}

// RenderUnit 生成 systemd unit 内容。
func RenderUnit(opt Options, binPath string, appArgs []string) (string, error) {
	args := []string{binPath}
	args = append(args, appArgs...)
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		q, err := systemdQuote(a)
		if err != nil {
			return "", err
		}
		quoted = append(quoted, q)
	}
	desc := opt.Description
	if desc == "" {
		desc = "Home Gate"
	}
	return fmt.Sprintf(`[Unit]
Description=%s
Documentation=https://github.com/linuxsuren/home-gate
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%s
WorkingDirectory=%s
ExecStart=%s
Restart=on-failure
RestartSec=5s
KillMode=process
TimeoutStopSec=30s

[Install]
WantedBy=multi-user.target
`, desc, opt.User, opt.WorkDir, strings.Join(quoted, " ")), nil
}

// systemdQuote 按 systemd 规则转义一个 ExecStart 参数。
// systemd 会展开 $VAR 和 %specifier，因此字面量分别写成 $$ 和 %%。
func systemdQuote(s string) (string, error) {
	if strings.ContainsAny(s, "\x00\r\n") {
		return "", fmt.Errorf("参数包含 systemd 不支持的控制字符: %q", s)
	}
	for _, r := range s {
		if r < 0x20 && r != '\t' {
			return "", fmt.Errorf("参数包含 systemd 不支持的控制字符: %q", s)
		}
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `$`, `$$`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	return `"` + s + `"`, nil
}

func validate(opt *Options, appArgs []string) error {
	opt.Name = strings.TrimSuffix(strings.TrimSpace(opt.Name), ".service")
	if !validName.MatchString(opt.Name) {
		return fmt.Errorf("服务名不合法 %q：只允许字母、数字、点、下划线和短横线，且以字母或数字开头", opt.Name)
	}
	if strings.TrimSpace(opt.User) == "" || strings.ContainsAny(opt.User, "\x00\r\n\t ") {
		return fmt.Errorf("运行用户不合法 %q", opt.User)
	}
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"工作目录", &opt.WorkDir}, {"二进制目录", &opt.BinDir}, {"unit 目录", &opt.UnitDir},
	} {
		if strings.TrimSpace(*field.value) == "" {
			return fmt.Errorf("%s不能为空", field.name)
		}
		abs, err := filepath.Abs(*field.value)
		if err != nil {
			return fmt.Errorf("%s %q 不是合法路径: %w", field.name, *field.value, err)
		}
		*field.value = abs
	}
	if strings.ContainsAny(opt.Description, "\x00\r\n") {
		return fmt.Errorf("服务描述不能包含换行")
	}
	for _, a := range appArgs {
		if strings.ContainsAny(a, "\x00\r\n") {
			return fmt.Errorf("启动参数包含换行: %q", a)
		}
	}
	return nil
}

func copyExecutable(src, dst string) (string, error) {
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		return "", err
	}
	if srcAbs == dstAbs {
		return dstAbs, nil // 已经运行在目标位置，无需自我覆盖
	}
	if err := os.MkdirAll(filepath.Dir(dstAbs), 0o755); err != nil {
		return "", fmt.Errorf("创建 %s 失败: %w", filepath.Dir(dstAbs), err)
	}
	in, err := os.Open(srcAbs)
	if err != nil {
		return "", fmt.Errorf("打开 %s 失败: %w", srcAbs, err)
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dstAbs), "."+filepath.Base(dstAbs)+"-*")
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("复制二进制失败: %w", err)
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("设置可执行权限失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dstAbs); err != nil {
		return "", fmt.Errorf("安装二进制到 %s 失败: %w", dstAbs, err)
	}
	return dstAbs, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".home-gate-unit-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func runSystemctl(args ...string) error {
	bin, err := exec.LookPath("systemctl")
	if err != nil {
		return fmt.Errorf("找不到 systemctl；该子命令仅支持 systemd Linux 系统: %w", err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl %s 失败: %w", strings.Join(args, " "), err)
	}
	return nil
}
