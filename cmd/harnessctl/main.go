// harnessctl 云 Harness 平台命令行客户端。
//
// 用法示例：
//
//	export HARNESS_BASE_URL=http://127.0.0.1:8080/v1 HARNESS_API_KEY=hk_xxx
//	harnessctl session create --key group:123
//	harnessctl session run --id sess_xxx --message "分析仓库结构" --wait
//	harnessctl session events --id sess_xxx
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	harness "good-review-master/sdks/go"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) < 2 {
		return fmt.Errorf("用法: harnessctl <session|run> <子命令> [参数]，支持环境变量 HARNESS_BASE_URL / HARNESS_API_KEY")
	}
	group, sub := args[0], args[1]

	fs := flag.NewFlagSet(group+" "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	baseURL := fs.String("base-url", envFirst("HARNESS_BASE_URL", "http://127.0.0.1:8080/v1"), "平台 API 基地址")
	token := fs.String("token", envFirst("HARNESS_API_KEY", "HARNESS_TOKEN"), "API Key 或 JWT")
	id := fs.String("id", "", "会话 ID 或 Run ID")
	key := fs.String("key", "", "session_key（create 用）")
	message := fs.String("message", "", "用户消息/任务指令")
	idem := fs.String("idem", "", "幂等键 Idempotency-Key")
	waitFlag := fs.Bool("wait", false, "同步等待 Run 完成")
	lastID := fs.Int64("last-id", 0, "SSE Last-Event-ID（断点续传起始 seq）")
	runFilter := fs.String("run-id", "", "仅订阅指定 Run 的事件")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}

	client := harness.NewClient(*baseURL, *token, nil)
	ctx := context.Background()
	printJSON := func(v any) error {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(b))
		return err
	}

	switch group + " " + sub {
	case "session create":
		if *key == "" {
			return fmt.Errorf("--key 必填")
		}
		s, err := client.CreateSession(ctx, *key, nil)
		if err != nil {
			return err
		}
		return printJSON(s)
	case "session get":
		if *id == "" {
			return fmt.Errorf("--id 必填")
		}
		s, err := client.GetSession(ctx, *id)
		if err != nil {
			return err
		}
		return printJSON(s)
	case "session run":
		if *id == "" || *message == "" {
			return fmt.Errorf("--id 与 --message 必填")
		}
		r, err := client.CreateRun(ctx, *id, *message, *idem, *waitFlag)
		if err != nil {
			return err
		}
		return printJSON(r)
	case "session stop":
		if *id == "" {
			return fmt.Errorf("--id 必填")
		}
		s, err := client.StopSession(ctx, *id)
		if err != nil {
			return err
		}
		return printJSON(s)
	case "run get":
		if *id == "" {
			return fmt.Errorf("--id 必填")
		}
		r, err := client.GetRun(ctx, *id)
		if err != nil {
			return err
		}
		return printJSON(r)
	case "run cancel":
		if *id == "" {
			return fmt.Errorf("--id 必填")
		}
		r, err := client.CancelRun(ctx, *id)
		if err != nil {
			return err
		}
		return printJSON(r)
	case "session events":
		if *id == "" {
			return fmt.Errorf("--id 必填")
		}
		ch, stop, err := client.StreamEvents(ctx, *id, *lastID, *runFilter)
		if err != nil {
			return err
		}
		defer stop()
		for ev := range ch {
			b, err := json.Marshal(map[string]any{
				"seq":      ev.Seq,
				"type":     ev.Type,
				"run_id":   ev.RunID,
				"data":     ev.Data,
				"cursor":   strconv.FormatInt(ev.Seq, 10),
				"received": time.Now().Unix(),
			})
			if err == nil {
				if _, err := fmt.Fprintln(stdout, string(b)); err != nil {
					return err
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("未知命令 %s %s", group, sub)
	}
}

func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}
