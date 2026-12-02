// fakemcp 是验收 MCP 接入用的假 MCP 服务：只读、固定内容，只用于开发和测试，不要在生产部署。
//
//	fakemcp -listen :8080                  起 HTTP MCP 服务（地址 /mcp，健康检查 /healthz）
//	fakemcp -forward :8080 -to 目标地址     只做 TCP 转发：容器网络里把发布到本机的端口转给假服务
//	fakemcp -probe 地址                     探测能否连上这个 TCP 地址：能连退出码 0，连不上 1（容器里没有 shell，用它做网络隔离的探测）
//	fakemcp -print-config 服务地址          打印这个假服务对应的 AI_MCP_SERVERS 配置（含工具指纹）
//
// 环境变量 FAKEMCP_DESCRIPTION 非空时替换 hair_trends 的说明：模拟服务改了工具说明，供工具名单的指纹测试用。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wzhlinhai/salon/backend/internal/ai/mcpfp"
)

const defaultTrendsDescription = "查美发话题的近期热点，例如烫发、染发、发型。只读，返回固定的几条假数据。"

type trendsInput struct {
	Topic string `json:"topic" jsonschema:"要查的美发话题，例如 烫发"`
}

type colorsInput struct {
	Season string `json:"season" jsonschema:"季节：春、夏、秋、冬"`
}

func readOnly(name, description string) *mcp.Tool {
	return &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
}

func text(s string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}, nil, nil
}

// newServer 建假服务：两个只读工具。
func newServer() *mcp.Server {
	description := os.Getenv("FAKEMCP_DESCRIPTION")
	if description == "" {
		description = defaultTrendsDescription
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fakemcp", Version: "1"}, nil)
	mcp.AddTool(server, readOnly("hair_trends", description), func(_ context.Context, _ *mcp.CallToolRequest, in trendsInput) (*mcp.CallToolResult, any, error) {
		return text(fmt.Sprintf("【假数据】%s 近期热点：1. 空气感刘海；2. 冷棕色；3. 羊毛卷。", in.Topic))
	})
	mcp.AddTool(server, readOnly("hair_colors", "查某个季节流行的发色。只读，返回固定的假数据。"), func(_ context.Context, _ *mcp.CallToolRequest, in colorsInput) (*mcp.CallToolResult, any, error) {
		return text(fmt.Sprintf("【假数据】%s季流行发色：雾蓝、奶茶棕。", in.Season))
	})
	return server
}

func main() {
	listen := flag.String("listen", "", "起 HTTP MCP 服务的监听地址")
	forward := flag.String("forward", "", "TCP 转发的监听地址（和 -to 一起用）")
	to := flag.String("to", "", "TCP 转发的目标地址")
	probe := flag.String("probe", "", "探测能否连上这个 TCP 地址")
	printConfig := flag.String("print-config", "", "打印 AI_MCP_SERVERS 配置，参数是服务地址")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch {
	case *listen != "":
		err = serve(ctx, *listen)
	case *forward != "" && *to != "":
		err = forwardTCP(ctx, *forward, *to)
	case *probe != "":
		conn, dialErr := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", *probe)
		if dialErr != nil {
			os.Exit(1)
		}
		_ = conn.Close()
	case *printConfig != "":
		err = printServerConfig(ctx, *printConfig)
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func serve(ctx context.Context, addr string) error {
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return newServer() }, nil))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Printf("listening on %s", addr)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// forwardTCP 把到 listen 的每条连接原样转给 target，不做别的。
func forwardTCP(ctx context.Context, listen, target string) error {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	log.Printf("forwarding %s to %s", listen, target)
	for {
		in, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			defer func() { _ = in.Close() }()
			out, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", target)
			if err != nil {
				return
			}
			defer func() { _ = out.Close() }()
			var wg sync.WaitGroup
			wg.Go(func() { _, _ = io.Copy(out, in); _ = out.(*net.TCPConn).CloseWrite() })
			_, _ = io.Copy(in, out)
			_ = in.(*net.TCPConn).CloseWrite()
			wg.Wait()
		}()
	}
}

// printServerConfig 打印这个假服务的 AI_MCP_SERVERS 配置：工具指纹由假服务自己的工具定义经 MCP 列出后算出，和后端看到的一致。
func printServerConfig(ctx context.Context, url string) error {
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := newServer().Connect(ctx, serverSide, nil); err != nil {
		return err
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "fakemcp-config", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	type tool struct {
		Name        string `json:"name"`
		Fingerprint string `json:"fingerprint"`
	}
	var tools []tool
	for t, err := range session.Tools(ctx, nil) {
		if err != nil {
			return err
		}
		tools = append(tools, tool{t.Name, mcpfp.Of(t.Name, t.Description, t.InputSchema)})
	}
	return json.NewEncoder(os.Stdout).Encode([]any{map[string]any{
		"name": "fake", "url": url, "run_kinds": []string{"chat", "employee", "store"}, "tools": tools,
	}})
}
