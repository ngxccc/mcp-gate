package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// ServeStdio runs the MCP JSON-RPC protocol over newline-delimited stdin/stdout.
// Incoming requests are dispatched concurrently so notifications/cancelled can
// abort long-running in-flight tool calls immediately.
func (s *Server) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	br := bufio.NewReaderSize(in, 64*1024)
	var (
		writeMu sync.Mutex
		wg      sync.WaitGroup
	)
	writePayload := func(payload any) {
		data, err := json.Marshal(payload)
		if err != nil {
			return
		}
		data = append(data, '\n')
		writeMu.Lock()
		_, _ = out.Write(data)
		writeMu.Unlock()
	}

	for {
		line, err := readStdioLine(br, MaxBodyBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			if errors.Is(err, errLineTooLong) {
				writePayload(map[string]any{
					"jsonrpc": "2.0",
					"id":      nil,
					"error":   map[string]any{"code": -32700, "message": "Request exceeds max body size"},
				})
				continue
			}
			wg.Wait()
			return err
		}

		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			isBatch := trimmed[0] == '['
			var msgs []rpcMsg
			var parseErr error
			if isBatch {
				parseErr = json.Unmarshal(trimmed, &msgs)
			} else {
				var m rpcMsg
				parseErr = json.Unmarshal(trimmed, &m)
				if parseErr == nil {
					msgs = []rpcMsg{m}
				}
			}
			if parseErr != nil {
				writePayload(map[string]any{
					"jsonrpc": "2.0",
					"id":      nil,
					"error":   map[string]any{"code": -32700, "message": "Parse error"},
				})
			} else if !isBatch && len(msgs) == 1 && msgs[0].Method == "notifications/cancelled" {
				// Execute cancellations synchronously on the reader loop so they
				// abort in-flight goroutines without waiting.
				_ = s.handleRPC(ctx, "stdio://local", msgs[0])
			} else {
				batchMsgs := msgs
				batchFlag := isBatch
				wg.Add(1)
				go func() {
					defer wg.Done()
					var outs []map[string]any
					for _, m := range batchMsgs {
						if resp := s.handleRPC(ctx, "stdio://local", m); resp != nil {
							outs = append(outs, resp)
						}
					}
					if len(outs) == 0 {
						return
					}
					if batchFlag {
						writePayload(outs)
					} else {
						writePayload(outs[0])
					}
				}()
			}
		}

		if errors.Is(err, io.EOF) {
			break
		}
		if ctx.Err() != nil {
			break
		}
	}

	wg.Wait()
	return nil
}

var errLineTooLong = errors.New("stdio line too long")

func readStdioLine(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			// Drain remainder of the oversized line.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			return nil, errLineTooLong
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}
