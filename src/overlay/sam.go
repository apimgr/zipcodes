package overlay

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

type bufioReader = bufio.Reader

type samReply struct {
	topic  string
	action string
	kv     map[string]string
}

var i2pBase64 = base64.NewEncoding("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-~")

func parseSAMReply(line string) *samReply {
	line = strings.TrimSpace(line)
	reply := &samReply{kv: make(map[string]string)}
	if i := strings.Index(line, `MESSAGE="`); i >= 0 {
		message := line[i+len(`MESSAGE=`):]
		if end := strings.LastIndex(message, `"`); end >= 1 {
			message = message[1:end]
		}
		reply.kv["MESSAGE"] = message
		line = strings.TrimSpace(line[:i])
	}
	fields := strings.Fields(line)
	if len(fields) >= 2 {
		reply.topic, reply.action = fields[0], fields[1]
		for _, field := range fields[2:] {
			if key, value, ok := strings.Cut(field, "="); ok {
				reply.kv[key] = value
			}
		}
	}
	return reply
}

func samCommand(conn net.Conn, reader *bufio.Reader, timeout time.Duration, format string, args ...any) (*samReply, error) {
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, fmt.Errorf("set SAM deadline: %w", err)
	}
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	if _, err := fmt.Fprintf(conn, format+"\n", args...); err != nil {
		return nil, fmt.Errorf("SAM write: %w", err)
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("SAM read: %w", err)
	}
	return parseSAMReply(line), nil
}

func samDial(ctx context.Context, address string) (net.Conn, *bufio.Reader, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, nil, err
	}
	reader := bufio.NewReader(conn)
	helloTimeout := 10 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < helloTimeout {
			helloTimeout = remaining
		}
	}
	if helloTimeout <= 0 {
		_ = conn.Close()
		return nil, nil, context.DeadlineExceeded
	}
	reply, err := samCommand(conn, reader, helloTimeout, "HELLO VERSION MIN=3.1 MAX=3.3")
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if reply.kv["RESULT"] != "OK" {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("SAM HELLO: %s %s", reply.kv["RESULT"], reply.kv["MESSAGE"])
	}
	return conn, reader, nil
}

func destinationBytes(priv string) ([]byte, error) {
	raw, err := i2pBase64.DecodeString(priv)
	if err != nil || len(raw) < 387 {
		return nil, errors.New("invalid destination key")
	}
	length := 387 + int(binary.BigEndian.Uint16(raw[385:387]))
	if len(raw) < length {
		return nil, errors.New("truncated destination key")
	}
	return raw[:length], nil
}
