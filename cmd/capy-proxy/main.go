package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"capy-proxy/internal/pool"
	"capy-proxy/internal/register"
)

func main() {
	if err := register.ExecWindowChrome(); err != nil {
		fmt.Fprintln(os.Stderr, "无法启动窗口浏览器")
		os.Exit(1)
	}
	root := flag.String("root", ".", "项目根目录")
	data := flag.String("data", os.Getenv("CAPY_RELAY_DATA"), "账号和号池数据目录")
	config := flag.String("config", os.Getenv("CAPY_CONFIG_FILE"), "配置文件")
	role := flag.String("role", "", "内部进程角色")
	flag.Parse()
	if *role != "" {
		if flag.NArg() != 0 || (*role != "account" && *role != "worker" && *role != "login" && *role != "register") {
			fmt.Fprintln(os.Stderr, "无效的内部进程角色")
			os.Exit(2)
		}
		ctx, cancel := signalContext()
		defer cancel()
		var err error
		switch *role {
		case "account":
			err = pool.RunAccount(ctx)
		case "worker":
			err = pool.RunWorker(ctx)
		case "register":
			err = register.Worker(ctx, os.Stdin, os.Stdout)
		case "login":
			err = pool.RunLogin(ctx)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "此程序只启动服务器，不接受子命令；请在 /admin 管理账号。")
		os.Exit(2)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	code := make(chan int, 1)
	go func() {
		select {
		case s := <-signals:
			if s == syscall.SIGINT {
				code <- 130
			} else {
				code <- 143
			}
			cancel()
		case <-ctx.Done():
		}
	}()
	err := pool.Run(ctx, pool.Options{Root: *root, Data: *data, Config: *config})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	select {
	case exit := <-code:
		os.Exit(exit)
	default:
	}
}

func signalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case <-ch:
			cancel()
		case <-ctx.Done():
		}
		signal.Stop(ch)
	}()
	return ctx, cancel
}
