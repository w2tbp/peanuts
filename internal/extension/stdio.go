package extension

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	stdioMaxLineBytes = 8 << 20
	stderrTailBytes   = 4096
)

type stdioConn struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	writeMu   sync.Mutex
	mu        sync.Mutex
	nextID    int64
	pending   map[int64]chan *jsonRPCResponse
	closed    bool
	closeOnce sync.Once
	cancel    context.CancelFunc
	done      chan struct{}
	wg        sync.WaitGroup
	stderrMu  sync.Mutex
	stderrBuf []byte
	exited    atomic.Bool
	log       *slog.Logger
}

func mergeEnv(base []string, extra map[string]string) []string {
	out := make([]string, 0, len(base)+len(extra))
	index := map[string]int{}
	for _, kv := range base {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		lower := strings.ToUpper(key)
		if runtime.GOOS == "windows" {
			index[lower] = len(out)
		} else {
			index[key] = len(out)
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		key := k
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(k)
		}
		entry := k + "=" + v
		if i, ok := index[key]; ok {
			out[i] = entry
		} else {
			index[key] = len(out)
			out = append(out, entry)
		}
	}
	return out
}

func startStdio(command string, args []string, env map[string]string, log *slog.Logger) (*stdioConn, error) {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = mergeEnv(os.Environ(), env)
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("创建标准输入失败: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("创建标准输出失败: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("创建标准错误失败: %w", err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("启动扩展进程失败: %w", err)
	}
	c := &stdioConn{
		cmd:     cmd,
		stdin:   stdin,
		pending: map[int64]chan *jsonRPCResponse{},
		cancel:  cancel,
		done:    make(chan struct{}),
		log:     log,
	}
	c.wg.Add(3)
	go func() {
		defer c.wg.Done()
		c.readLoop(stdout)
	}()
	go func() {
		defer c.wg.Done()
		c.readStderr(stderr)
	}()
	go func() {
		defer c.wg.Done()
		c.waitProcess()
	}()
	return c, nil
}

func (c *stdioConn) readStderr(r io.Reader) {
	buf := make([]byte, 2048)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.stderrMu.Lock()
			c.stderrBuf = append(c.stderrBuf, buf[:n]...)
			if len(c.stderrBuf) > stderrTailBytes {
				c.stderrBuf = c.stderrBuf[len(c.stderrBuf)-stderrTailBytes:]
			}
			c.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (c *stdioConn) stderrTail() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(string(c.stderrBuf))
}

func (c *stdioConn) waitProcess() {
	err := c.cmd.Wait()
	c.mu.Lock()
	for id, ch := range c.pending {
		delete(c.pending, id)
		msg := c.exitDescriptionLocked()
		select {
		case ch <- &jsonRPCResponse{Error: &RPCError{Code: -32000, Message: msg}}:
		default:
		}
	}
	c.mu.Unlock()
	if err != nil {
		c.log.Debug("extension process exited", "err", err)
	}
	close(c.done)
}

func (c *stdioConn) exitDescriptionLocked() string {
	msg := "扩展进程已退出"
	if tail := c.stderrTail(); tail != "" {
		msg += "：" + truncateRunes(tail, 400)
	}
	return msg
}

func (c *stdioConn) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), stdioMaxLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg jsonRPCResponse
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			// Servers sometimes log to stdout; ignore non-JSON lines.
			c.log.Debug("extension stdout non-json line", "line", truncateRunes(line, 200))
			continue
		}
		if len(msg.Method) > 0 {
			if hasRPCID(msg.ID) {
				c.handleServerRequest(&msg)
			}
			// Server notification; ignore.
			continue
		}
		if !hasRPCID(msg.ID) {
			continue
		}
		var id int64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			continue
		}
		c.mu.Lock()
		ch := c.pending[id]
		if ch != nil {
			delete(c.pending, id)
		}
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- &msg:
			default:
			}
		}
	}
	if err := sc.Err(); err != nil {
		c.log.Debug("extension stdout read error", "err", err)
	}
	c.mu.Lock()
	for id, ch := range c.pending {
		delete(c.pending, id)
		select {
		case ch <- &jsonRPCResponse{Error: &RPCError{Code: -32000, Message: "扩展连接已断开"}}:
		default:
		}
	}
	c.mu.Unlock()
}

func (c *stdioConn) handleServerRequest(req *jsonRPCResponse) {
	var result any = map[string]any{}
	var rpcErr *RPCError
	switch req.Method {
	case "ping":
		// empty object result
	default:
		rpcErr = &RPCError{Code: -32601, Message: "Method not found: " + req.Method}
	}
	resp := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(req.ID)}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	c.writeLine(data)
}

func (c *stdioConn) writeLine(data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return errors.New("扩展连接已关闭")
	}
	if _, err := c.stdin.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("写入扩展进程失败: %w", err)
	}
	return nil
}

func (c *stdioConn) Call(ctx context.Context, method string, params any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := atomic.AddInt64(&c.nextID, 1)
	ch := make(chan *jsonRPCResponse, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("扩展连接已关闭")
	}
	c.pending[id] = ch
	c.mu.Unlock()
	req := jsonRPCRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}
	data, err := json.Marshal(req)
	if err != nil {
		c.removePending(id)
		return fmt.Errorf("编码请求失败: %w", err)
	}
	if err := c.writeLine(data); err != nil {
		c.removePending(id)
		return err
	}
	select {
	case resp := <-ch:
		return decodeRPCResponse(resp, out)
	case <-ctx.Done():
		c.removePending(id)
		return ctx.Err()
	}
}

func (c *stdioConn) removePending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *stdioConn) Notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(jsonRPCNotification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("编码通知失败: %w", err)
	}
	return c.writeLine(data)
}

func (c *stdioConn) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		_ = c.stdin.Close()
		if c.cancel != nil {
			c.cancel()
		}
		_ = c.cmd.Process.Kill()
		c.wg.Wait()
		select {
		case <-c.done:
		default:
		}
	})
	return nil
}
