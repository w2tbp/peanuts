// Command peanuts is the single binary for the peanuts QQ bot platform:
// it runs the bot and admin console, validates configuration and probes
// upstream connectivity.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"peanuts/internal/app"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `用法: peanuts <子命令> [参数]

子命令:
  serve [--config path] [--data dir]   启动机器人与管理台（默认）
  check [--config path] [--data dir]   校验配置并探测 LLM / QQ 连通性
  version                              打印版本
  help                                 显示本帮助

不带子命令时等价于 serve。
`)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runServe(nil, stderr)
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stderr)
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "peanuts %s\n", version)
		return 0
	case "help", "--help", "-h":
		usage(stdout)
		return 0
	default:
		if strings.HasPrefix(args[0], "-") {
			return runServe(args, stderr)
		}
		fmt.Fprintf(stderr, "peanuts: 未知子命令 %q\n\n", args[0])
		usage(stderr)
		return 2
	}
}

type commonFlags struct {
	configPath string
	dataDir    string
}

func parseFlags(name string, args []string, stderr io.Writer) (commonFlags, int, bool) {
	var f commonFlags
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.configPath, "config", "", "配置文件路径（默认 <data>/config.yaml）")
	fs.StringVar(&f.dataDir, "data", "data", "数据目录")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return f, 0, false
		}
		return f, 2, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "peanuts %s: 多余的参数: %s\n", name, strings.Join(fs.Args(), " "))
		return f, 2, false
	}
	return f, 0, true
}

func runServe(args []string, stderr io.Writer) int {
	f, code, ok := parseFlags("serve", args, stderr)
	if !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a, err := app.New(ctx, app.Options{ConfigPath: f.configPath, DataDir: f.dataDir, Version: version})
	if err != nil {
		fmt.Fprintf(stderr, "peanuts: %v\n", err)
		return 1
	}
	runErr := a.Run(ctx)
	closeErr := a.Close()
	if runErr != nil {
		fmt.Fprintf(stderr, "peanuts: %v\n", runErr)
		return 1
	}
	if closeErr != nil {
		fmt.Fprintf(stderr, "peanuts: close: %v\n", closeErr)
		return 1
	}
	return 0
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	f, code, ok := parseFlags("check", args, stderr)
	if !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a, err := app.New(ctx, app.Options{ConfigPath: f.configPath, DataDir: f.dataDir, Version: version})
	if err != nil {
		fmt.Fprintf(stderr, "配置无效: %v\n", err)
		return 1
	}
	defer a.Close()

	fmt.Fprintf(stdout, "peanuts %s 配置检查\n", version)
	for _, w := range a.Warnings() {
		fmt.Fprintf(stdout, "  [警告] %s\n", w)
	}

	failed := false
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	n, perr := a.ProbeLLM(pctx)
	cancel()
	if perr != nil {
		failed = true
		fmt.Fprintf(stdout, "  [失败] LLM: %v\n", perr)
	} else {
		fmt.Fprintf(stdout, "  [通过] LLM: %d 个模型可用\n", n)
	}

	probes := a.ProbeChannels(ctx)
	if len(probes) == 0 {
		fmt.Fprintln(stdout, "  [跳过] 没有启用的通道")
	}
	for _, p := range probes {
		switch {
		case p.Skipped:
			reason := p.Reason
			if reason == "" {
				reason = "适配器不支持探测"
			}
			fmt.Fprintf(stdout, "  [跳过] 通道 %s: %s\n", p.ID, reason)
		case p.Err != nil:
			failed = true
			fmt.Fprintf(stdout, "  [失败] 通道 %s: %v\n", p.ID, p.Err)
		default:
			fmt.Fprintf(stdout, "  [通过] 通道 %s: 凭证有效，网关可达\n", p.ID)
		}
	}
	if failed {
		fmt.Fprintln(stdout, "检查未通过")
		return 1
	}
	fmt.Fprintln(stdout, "检查通过")
	return 0
}
