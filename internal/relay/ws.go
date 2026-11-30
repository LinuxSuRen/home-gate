package relay

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// WSConn 是仅实现 RFC 6455 必要部分的 WebSocket 连接：文本帧、ping/pong/close、
// 客户端掩码、服务端不掩码。不处理分片（本包发送的消息永不分片）。
type WSConn struct {
	conn       net.Conn
	br         *bufio.Reader
	bw         *bufio.Writer
	mu         sync.Mutex // 保护 bw 的并发写
	client     bool       // 客户端帧必须掩码
	maxPayload int64
}

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func newWSConn(conn net.Conn, br *bufio.Reader, bw *bufio.Writer, client bool) *WSConn {
	return &WSConn{conn: conn, br: br, bw: bw, client: client, maxPayload: 64 << 20}
}

func wsAccept(key string) string {
	h := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

// Upgrade 把 HTTP 请求升级为 WebSocket 服务端连接。
func Upgrade(w http.ResponseWriter, r *http.Request) (*WSConn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return nil, fmt.Errorf("not a websocket upgrade request")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return nil, fmt.Errorf("unsupported websocket version")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		return nil, fmt.Errorf("missing Sec-WebSocket-Key")
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, fmt.Errorf("hijacking not supported")
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	c := newWSConn(conn, buf.Reader, buf.Writer, false)
	_, err = fmt.Fprintf(c.bw,
		"HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: %s\r\n\r\n", wsAccept(key))
	if err != nil {
		conn.Close()
		return nil, err
	}
	if err := c.bw.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

// Dial 建立 WebSocket 客户端连接。支持 ws/wss 及 http/https（自动等价转换）。
func Dial(ctx context.Context, rawURL, token string) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "ws", "http":
		u.Scheme = "ws"
	case "wss", "https":
		u.Scheme = "wss"
	default:
		return nil, fmt.Errorf("unsupported websocket scheme: %s", u.Scheme)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	address := net.JoinHostPort(u.Hostname(), port)
	d := &net.Dialer{Timeout: 10 * time.Second}

	var conn net.Conn
	if u.Scheme == "wss" {
		conn, err = tls.DialWithDialer(d, "tcp", address, &tls.Config{
			ServerName: u.Hostname(), MinVersion: tls.VersionTLS12,
		})
	} else {
		conn, err = d.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, err
	}

	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	_, err = fmt.Fprintf(conn,
		"GET %s HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Key: %s\r\n"+
			"Sec-WebSocket-Version: 13\r\n"+
			"Authorization: Bearer %s\r\n"+
			"User-Agent: home-gate-relay-agent\r\n\r\n",
		path, u.Host, key, token)
	if err != nil {
		conn.Close()
		return nil, err
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("websocket handshake failed: HTTP %d", resp.StatusCode)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") ||
		subtle.ConstantTimeCompare([]byte(resp.Header.Get("Sec-WebSocket-Accept")), []byte(wsAccept(key))) != 1 {
		conn.Close()
		return nil, fmt.Errorf("invalid websocket handshake response")
	}
	return newWSConn(conn, br, bufio.NewWriter(conn), true), nil
}

// SetDeadline 设置底层连接的读写截止时间，用于心跳超时。
func (c *WSConn) SetDeadline(t time.Time) error { return c.conn.SetDeadline(t) }

func (c *WSConn) Close() error { return c.conn.Close() }

// WriteFrame 写一帧。同一连接上的写由 mu 串行化。
func (c *WSConn) WriteFrame(opcode byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	header := make([]byte, 0, 14)
	header = append(header, 0x80|opcode) // FIN + opcode
	maskBit := byte(0)
	if c.client {
		maskBit = 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		header = append(header, maskBit|byte(n))
	case n <= 0xffff:
		header = append(header, maskBit|126, byte(n>>8), byte(n))
	default:
		header = append(header, maskBit|127,
			byte(uint64(n)>>56), byte(uint64(n)>>48), byte(uint64(n)>>40), byte(uint64(n)>>32),
			byte(uint64(n)>>24), byte(uint64(n)>>16), byte(uint64(n)>>8), byte(uint64(n)))
	}

	out := header
	if c.client {
		mask := make([]byte, 4)
		if _, err := rand.Read(mask); err != nil {
			return err
		}
		out = append(out, mask...)
		masked := make([]byte, n)
		for i, b := range payload {
			masked[i] = b ^ mask[i%4]
		}
		out = append(out, masked...)
	} else {
		out = append(out, payload...)
	}
	if _, err := c.bw.Write(out); err != nil {
		return err
	}
	return c.bw.Flush()
}

func (c *WSConn) WriteJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteFrame(1, b)
}

// readFrame 读取一帧，自动回复 ping、忽略 pong；返回第一个数据帧。
func (c *WSConn) readFrame() (byte, []byte, error) {
	for {
		var h [2]byte
		if _, err := io.ReadFull(c.br, h[:]); err != nil {
			return 0, nil, err
		}
		opcode := h[0] & 0x0f
		masked := h[1]&0x80 != 0
		length := int64(h[1] & 0x7f)
		switch length {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, nil, err
			}
			length = int64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, nil, err
			}
			length = int64(binary.BigEndian.Uint64(b[:]))
		}
		if length < 0 || length > c.maxPayload {
			return 0, nil, fmt.Errorf("websocket frame too large: %d", length)
		}
		// RFC 6455：客户端发出的帧必须掩码，服务端发出的帧不得掩码。
		if masked == c.client {
			return 0, nil, fmt.Errorf("invalid websocket mask bit: client=%v masked=%v", c.client, masked)
		}

		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}

		switch opcode {
		case 9: // ping -> pong
			if err := c.WriteFrame(10, payload); err != nil {
				return 0, nil, err
			}
			continue
		case 10: // pong
			continue
		case 8: // close
			return 0, nil, io.EOF
		case 1, 2:
			return opcode, payload, nil
		default:
			return 0, nil, fmt.Errorf("unsupported websocket opcode: %d", opcode)
		}
	}
}

// ReadJSON 阻塞读取下一个文本/二进制帧并解析为 JSON。
func (c *WSConn) ReadJSON(v any) error {
	_, payload, err := c.readFrame()
	if err != nil {
		return err
	}
	return json.Unmarshal(payload, v)
}
