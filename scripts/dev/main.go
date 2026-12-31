// Command dev is the single cross-platform task entry for peanuts.
//
// Usage (from the repository root, or any directory when compiled):
//
//	go run ./scripts/dev <task> [action] [flags]
//
// Tasks: build | check | serve | test | deploy (action: up | down | logs | ps)
// Flags: -skip-web -check -race -version -data-dir
// Environment fallbacks: SKIP_WEB CHECK RACE VERSION DATA_DIR.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type options struct {
	skipWeb bool
	check   bool
	race    bool
	version string
	dataDir string
}

type invocation struct {
	task   string
	action string
	opts   options
}

type envLookup func(string) (string, bool)

func envOr(lookup envLookup, key, fallback string) string {
	if v, ok := lookup(key); ok && v != "" {
		return v
	}
	return fallback
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// parseInvocation resolves flags over environment-variable defaults. Positional
// arguments come before the first flag: <task> [action] [-flags...].
func parseInvocation(args []string, lookup envLookup) (invocation, error) {
	cut := len(args)
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			cut = i
			break
		}
	}
	pos, flags := args[:cut], args[cut:]
	if len(pos) > 2 {
		return invocation{}, fmt.Errorf("多余的位置参数: %v", pos[2:])
	}
	inv := invocation{
		task:   "build",
		action: "up",
		opts: options{
			skipWeb: parseBool(envOr(lookup, "SKIP_WEB", "")),
			check:   parseBool(envOr(lookup, "CHECK", "")),
			race:    parseBool(envOr(lookup, "RACE", "")),
			version: envOr(lookup, "VERSION", "dev"),
			dataDir: envOr(lookup, "DATA_DIR", "data"),
		},
	}
	if len(pos) > 0 {
		inv.task = pos[0]
	}
	if len(pos) > 1 {
		inv.action = pos[1]
	}
	fs := flag.NewFlagSet("dev", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&inv.opts.skipWeb, "skip-web", inv.opts.skipWeb, "只构建后端，跳过前端")
	fs.BoolVar(&inv.opts.check, "check", inv.opts.check, "serve 前先执行 check")
	fs.BoolVar(&inv.opts.race, "race", inv.opts.race, "test 启用 -race")
	fs.StringVar(&inv.opts.version, "version", inv.opts.version, "构建版本号")
	fs.StringVar(&inv.opts.dataDir, "data-dir", inv.opts.dataDir, "数据目录")
	if err := fs.Parse(flags); err != nil {
		return invocation{}, err
	}
	if fs.NArg() > 0 {
		return invocation{}, fmt.Errorf("flag 后不支持位置参数: %v", fs.Args())
	}
	switch inv.task {
	case "build", "check", "serve", "test", "deploy":
	default:
		return invocation{}, fmt.Errorf("未知任务 %q（可用 build | check | serve | test | deploy）", inv.task)
	}
	if inv.task != "deploy" && len(pos) > 1 {
		return invocation{}, fmt.Errorf("只有 deploy 支持动作参数，收到 %q", inv.action)
	}
	if inv.task == "deploy" {
		switch inv.action {
		case "up", "down", "logs", "ps":
		default:
			return invocation{}, fmt.Errorf("未知 deploy 动作 %q（可用 up | down | logs | ps）", inv.action)
		}
	}
	return inv, nil
}

func usage(w io.Writer) {
	fmt.Fprint(w, `用法: go run ./scripts/dev <task> [action] [flags]

任务:
  build    构建管理台前端（可跳过）+ Go 单二进制到 build/peanuts[.exe]
  check    校验配置并探测 LLM / QQ 通道连通性
  serve    前台启动服务（可选先跑 check）
  test     go vet + go test + 前端构建（可选 -race）
  deploy   docker compose 操作，动作 up(默认) | down | logs | ps

flags（-flag 覆盖同名环境变量）:
  -skip-web   SKIP_WEB=1     只构建后端
  -check      CHECK=1        serve 前先执行 check
  -race       RACE=1         test 启用 -race
  -version    VERSION=x.y.z  构建版本号（默认 dev）
  -data-dir   DATA_DIR=path  数据目录（默认 data）
`)
}

// handleParseError returns the exit code for a parseInvocation error: -h/-help
// prints usage to stdout and exits 0; other errors print to stderr and exit 2.
func handleParseError(err error, stdout, stderr io.Writer) int {
	if errors.Is(err, flag.ErrHelp) {
		usage(stdout)
		return 0
	}
	fmt.Fprintf(stderr, "错误: %v\n", err)
	usage(stderr)
	return 2
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "错误: %v\n", err)
	os.Exit(1)
}

func findRoot() (string, error) {
	hasGoMod := func(dir string) bool {
		st, err := os.Stat(filepath.Join(dir, "go.mod"))
		return err == nil && !st.IsDir()
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
			if hasGoMod(dir) {
				return dir, nil
			}
			if parent := filepath.Dir(dir); parent == dir {
				break
			}
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		if hasGoMod(dir) {
			return dir, nil
		}
		if parent := filepath.Dir(dir); parent == dir {
			break
		}
	}
	return "", errors.New("找不到项目根目录（go.mod）")
}

func binaryPath(root, goos string) string {
	name := "peanuts"
	if goos == "windows" {
		name += ".exe"
	}
	return filepath.Join(root, "build", name)
}

func resolvePath(root, dir string) string {
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(root, dir)
}

// withEnv injects one variable into a child-process environment without
// mutating os.Environ (so a build cannot leak CGO_ENABLED=0 into later tasks).
func withEnv(base []string, key, value string) []string {
	out := make([]string, 0, len(base)+1)
	for _, item := range base {
		name, _, _ := strings.Cut(item, "=")
		if strings.EqualFold(name, key) {
			continue
		}
		out = append(out, item)
	}
	return append(out, key+"="+value)
}

func need(name string) error {
	if _, err := exec.LookPath(name); err != nil {
		return fmt.Errorf("找不到命令 %s，请先安装并加入 PATH", name)
	}
	return nil
}

func runCommand(dir string, env []string, name string, args ...string) error {
	fmt.Printf("\n==> %s %s\n", name, strings.Join(args, " "))
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env // nil inherits the current process environment
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// parseEnvFile reads a simple KEY=VALUE env file, ignoring comments/blank lines.
func parseEnvFile(path string) (map[string]string, error) {
	out := map[string]string{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
			value = value[1 : len(value)-1]
		}
		if key != "" {
			out[key] = value
		}
	}
	return out, nil
}

// resolveAPIKey falls back to deploy/peanuts.env and (on Windows) the user-level
// environment variable. It never prints the key.
func resolveAPIKey(root, goos string, lookup envLookup) string {
	if v, _ := lookup("DEEPSEEK_API_KEY"); v != "" {
		return v
	}
	if env, err := parseEnvFile(filepath.Join(root, "deploy", "peanuts.env")); err == nil {
		if v := env["DEEPSEEK_API_KEY"]; v != "" {
			return v
		}
	}
	if goos == "windows" {
		out, err := exec.Command("powershell", "-NoProfile", "-Command",
			"[Environment]::GetEnvironmentVariable('DEEPSEEK_API_KEY','User')").Output()
		if err == nil {
			return strings.TrimSpace(strings.ReplaceAll(string(out), "\r", ""))
		}
	}
	return ""
}

func commandEnv(root, goos string, lookup envLookup) []string {
	base := os.Environ()
	if key := resolveAPIKey(root, goos, lookup); key != "" {
		return withEnv(base, "DEEPSEEK_API_KEY", key)
	}
	fmt.Fprintln(os.Stderr, "警告：DEEPSEEK_API_KEY 未设置（当前环境、deploy/peanuts.env 与用户环境变量均未找到）")
	return base
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// ensureConfig creates <dataDir>/config.yaml from the example on first use.
func ensureConfig(root, dataDir string) (string, bool, error) {
	data := resolvePath(root, dataDir)
	cfg := filepath.Join(data, "config.yaml")
	if _, err := os.Stat(cfg); err == nil {
		return cfg, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	if err := copyFile(filepath.Join(root, "configs", "config.example.yaml"), cfg); err != nil {
		return "", false, err
	}
	fmt.Printf("已从示例生成 %s（首次启动请按需修改）\n", cfg)
	return cfg, true, nil
}

func ensureWeb(root string) error {
	if err := need("npm"); err != nil {
		return err
	}
	web := filepath.Join(root, "web")
	if _, err := os.Stat(filepath.Join(web, "node_modules")); errors.Is(err, os.ErrNotExist) {
		if err := runCommand(web, nil, "npm", "install"); err != nil {
			return err
		}
	}
	return runCommand(web, nil, "npm", "run", "build")
}

func buildTask(root, goos string, inv invocation) error {
	if err := need("go"); err != nil {
		return err
	}
	if !inv.opts.skipWeb {
		if err := ensureWeb(root); err != nil {
			return err
		}
	}
	bin := binaryPath(root, goos)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	env := withEnv(os.Environ(), "CGO_ENABLED", "0")
	if err := runCommand(root, env, "go", "build", "-trimpath",
		"-ldflags", "-s -w -X main.version="+inv.opts.version, "-o", bin, "./cmd/peanuts"); err != nil {
		return err
	}
	fmt.Printf("构建完成: %s\n", bin)
	return nil
}

func ensureBinary(root, goos string, inv invocation) (string, error) {
	bin := binaryPath(root, goos)
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	fmt.Fprintln(os.Stderr, "未找到二进制，先执行 build")
	return bin, buildTask(root, goos, inv)
}

func testTask(root string, inv invocation) error {
	if err := need("go"); err != nil {
		return err
	}
	if err := runCommand(root, nil, "go", "vet", "./..."); err != nil {
		return err
	}
	if inv.opts.race {
		if err := runCommand(root, nil, "go", "test", "-race", "./...", "-count=1"); err != nil {
			return err
		}
	} else if err := runCommand(root, nil, "go", "test", "./...", "-count=1"); err != nil {
		return err
	}
	return ensureWeb(root)
}

// prepareDeploy creates the two example files on first use and reports what it
// created so the caller can stop before launching with placeholder config.
func prepareDeploy(root string) ([]string, error) {
	deploy := filepath.Join(root, "deploy")
	var created []string
	envFile := filepath.Join(deploy, "peanuts.env")
	if _, err := os.Stat(envFile); errors.Is(err, os.ErrNotExist) {
		if err := copyFile(filepath.Join(deploy, "peanuts.env.example"), envFile); err != nil {
			return nil, err
		}
		created = append(created, envFile)
	} else if err != nil {
		return nil, err
	}
	cfg := filepath.Join(deploy, "data", "config.yaml")
	if _, err := os.Stat(cfg); errors.Is(err, os.ErrNotExist) {
		if err := copyFile(filepath.Join(root, "configs", "config.example.yaml"), cfg); err != nil {
			return nil, err
		}
		created = append(created, cfg)
	} else if err != nil {
		return nil, err
	}
	return created, nil
}

// missingDeployFiles lists the deploy bootstrap files that do not exist yet.
func missingDeployFiles(root string) []string {
	deploy := filepath.Join(root, "deploy")
	var missing []string
	for _, p := range []string{
		filepath.Join(deploy, "peanuts.env"),
		filepath.Join(deploy, "data", "config.yaml"),
	} {
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			missing = append(missing, p)
		}
	}
	return missing
}

func deployTask(root string, inv invocation) error {
	if inv.action != "up" {
		// Only "up" bootstraps example files; other actions must not create
		// placeholder config files in an uninitialized deploy directory.
		if missing := missingDeployFiles(root); len(missing) > 0 {
			return fmt.Errorf("deploy 尚未初始化，缺少 %s；请先执行 go run ./scripts/dev deploy up 生成示例文件",
				strings.Join(missing, "、"))
		}
	} else {
		created, err := prepareDeploy(root)
		if err != nil {
			return err
		}
		if len(created) > 0 {
			for _, f := range created {
				fmt.Printf("已生成 %s\n", f)
			}
			fmt.Println("请先填入真实密钥，并把容器内 server.listen 改为 0.0.0.0:8787，然后重新执行 deploy up。")
			fmt.Println("生产服务器若未安装 Go，可直接进入 deploy/ 执行 docker compose。")
			return nil
		}
	}
	if err := need("docker"); err != nil {
		return err
	}
	args := []string{"compose"}
	switch inv.action {
	case "up":
		args = append(args, "up", "-d", "--build")
	case "down":
		args = append(args, "down")
	case "logs":
		args = append(args, "logs", "-f")
	case "ps":
		args = append(args, "ps")
	}
	return runCommand(filepath.Join(root, "deploy"), nil, "docker", args...)
}

func execute(root, goos string, inv invocation, lookup envLookup) error {
	data := resolvePath(root, inv.opts.dataDir)
	switch inv.task {
	case "build":
		return buildTask(root, goos, inv)
	case "check", "serve":
		bin, err := ensureBinary(root, goos, inv)
		if err != nil {
			return err
		}
		if _, _, err := ensureConfig(root, inv.opts.dataDir); err != nil {
			return err
		}
		env := commandEnv(root, goos, lookup)
		if inv.task == "check" {
			return runCommand(root, env, bin, "check", "--data", data)
		}
		if inv.opts.check {
			if err := runCommand(root, env, bin, "check", "--data", data); err != nil {
				return err
			}
		}
		fmt.Printf("\n==> peanuts serve（管理台 http://127.0.0.1:8787，token 在 %s）\n",
			filepath.Join(data, "admin.token"))
		return runCommand(root, env, bin, "serve", "--data", data)
	case "test":
		return testTask(root, inv)
	case "deploy":
		return deployTask(root, inv)
	}
	return fmt.Errorf("未实现的任务 %q", inv.task)
}

func main() {
	inv, err := parseInvocation(os.Args[1:], os.LookupEnv)
	if err != nil {
		os.Exit(handleParseError(err, os.Stdout, os.Stderr))
	}
	root, err := findRoot()
	if err != nil {
		fail(err)
	}
	if err := execute(root, runtime.GOOS, inv, os.LookupEnv); err != nil {
		fail(err)
	}
}
