// Copyright 2026 Google Inc. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package fuse

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/jacobsa/fuse/fuseops"
	"github.com/jacobsa/fuse/internal/buffer"
	"github.com/jacobsa/fuse/internal/fusekernel"
)

func TestSanitizeMaxPagesAndWrite(t *testing.T) {
	pageSize := uint32(buffer.GetPageSize())
	defaultMaxWrite := uint32(buffer.MaxWriteSize)
	defaultMaxPages := uint16(max(uint32(buffer.MaxReadSize), uint32(buffer.MaxWriteSize)) / pageSize)

	tests := []struct {
		name       string
		inputPages uint16
		inputWrite uint32
		wantPages  uint16
		wantWrite  uint32
		wantErr    bool
		errSubstr  string
	}{
		{
			name:       "neither given",
			inputPages: 0,
			inputWrite: 0,
			wantPages:  defaultMaxPages,
			wantWrite:  defaultMaxWrite,
			wantErr:    false,
		},
		{
			name:       "only MaxWrite given (128KB)",
			inputPages: 0,
			inputWrite: 128 * 1024,
			wantPages:  defaultMaxPages, // max(128KB, 1MB) / 4KB
			wantWrite:  128 * 1024,
			wantErr:    false,
		},
		{
			name:       "only MaxWrite given (not page aligned, 129KB)",
			inputPages: 0,
			inputWrite: 129 * 1024,
			wantPages:  defaultMaxPages, // max(129KB, 1MB) / 4KB
			wantWrite:  129 * 1024,
			wantErr:    false,
		},
		{
			name:       "only MaxWrite given (larger than 1MB, e.g. 2MB)",
			inputPages: 0,
			inputWrite: 2 * 1024 * 1024,
			wantPages:  512, // 2MB / 4KB
			wantWrite:  2 * 1024 * 1024,
			wantErr:    false,
		},
		{
			name:       "only MaxPages given (valid, e.g. 256)",
			inputPages: 256,
			inputWrite: 0,
			wantPages:  256,
			wantWrite:  defaultMaxWrite, // 256 * 4KB
			wantErr:    false,
		},
		{
			name:       "only MaxPages given (small, e.g. 32)",
			inputPages: 32,
			inputWrite: 0,
			wantPages:  32,
			wantWrite:  128 * 1024, // 32 * 4KB
			wantErr:    false,
		},
		{
			name:       "only MaxPages given (very small, e.g. 1)",
			inputPages: 1,
			inputWrite: 0,
			wantPages:  1,
			wantWrite:  4096, // 1 * 4KB
			wantErr:    false,
		},
		{
			name:       "both given (valid, e.g. MaxPages=32, MaxWrite=128KB)",
			inputPages: 32,
			inputWrite: 128 * 1024,
			wantPages:  32,
			wantWrite:  128 * 1024,
			wantErr:    false,
		},
		{
			name:       "both given (invalid, MaxPages=16, MaxWrite=128KB)",
			inputPages: 16,
			inputWrite: 128 * 1024,
			wantPages:  16,
			wantWrite:  128 * 1024,
			wantErr:    true,
			errSubstr:  "must be at least MaxWrite",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Connection{
				cfg: MountConfig{
					MaxPages: tc.inputPages,
					MaxWrite: tc.inputWrite,
				},
			}

			err := c.sanitizeMaxPagesAndWrite()

			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if !strings.Contains(err.Error(), tc.errSubstr) {
					t.Errorf("expected error to contain %q, got: %v", tc.errSubstr, err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if c.cfg.MaxPages != tc.wantPages {
					t.Errorf("MaxPages = %d, want %d", c.cfg.MaxPages, tc.wantPages)
				}
				if c.cfg.MaxWrite != tc.wantWrite {
					t.Errorf("MaxWrite = %d, want %d", c.cfg.MaxWrite, tc.wantWrite)
				}
			}
		})
	}
}

func TestConnectionNumReaders(t *testing.T) {
	tests := []struct {
		name  string
		input int
		want  int
	}{
		{name: "unset defaults to 1", input: 0, want: 1},
		{name: "negative defaults to 1", input: -4, want: 1},
		{name: "explicit 1", input: 1, want: 1},
		{name: "explicit 8", input: 8, want: 8},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Connection{
				cfg: MountConfig{
					NumReaders: tc.input,
				},
			}
			if got := c.NumReaders(); got != tc.want {
				t.Errorf("NumReaders() = %d, want %d", got, tc.want)
			}
		})
	}
}

func buildInMessage(opcode uint32, unique uint64, payload []byte) []byte {
	buf := make([]byte, fusekernel.InHeaderSize+len(payload))
	hdr := (*fusekernel.InHeader)(unsafe.Pointer(&buf[0]))
	hdr.Len = uint32(len(buf))
	hdr.Opcode = opcode
	hdr.Unique = unique
	hdr.Nodeid = 1
	copy(buf[fusekernel.InHeaderSize:], payload)
	return buf
}

func readOutHeader(t *testing.T, fd int) fusekernel.OutHeader {
	t.Helper()
	var buf [64]byte
	n, err := syscall.Read(fd, buf[:])
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	if n != buffer.OutMessageHeaderSize {
		t.Fatalf("reply size = %d, want %d", n, buffer.OutMessageHeaderSize)
	}
	return *(*fusekernel.OutHeader)(unsafe.Pointer(&buf[0]))
}

// newTestConnection returns a Connection backed by a socketpair and the peer
// ("kernel") fd. It uses SOCK_DGRAM to match /dev/fuse single-request-per-read
// framing (SOCK_STREAM under fuse-t's two-step ReadSingle) and skips Init(),
// leaving c.protocol at its zero value.
func newTestConnection(t *testing.T, errorLogger *log.Logger) (*Connection, int) {
	t.Helper()
	sockType := syscall.SOCK_DGRAM
	if fusekernel.IsPlatformFuseT {
		sockType = syscall.SOCK_STREAM
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, sockType, 0)
	if err != nil {
		t.Fatalf("Socketpair: %v", err)
	}
	kernelFD := fds[0]
	devFile := os.NewFile(uintptr(fds[1]), "test-dev-fuse")
	t.Cleanup(func() {
		_ = devFile.Close()
		_ = syscall.Close(kernelFD)
	})

	tv := syscall.Timeval{Sec: 10}
	if err := syscall.SetsockoptTimeval(kernelFD, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv); err != nil {
		t.Fatalf("SetsockoptTimeval: %v", err)
	}

	c := &Connection{
		cfg:              MountConfig{OpContext: context.Background()},
		errorLogger:      errorLogger,
		dev:              devFile,
		cancelFuncs:      make(map[uint64]func()),
		inMessageBufSize: buffer.GetPageSize() + buffer.MaxWriteSize,
	}
	return c, kernelFD
}

func TestReadOpMalformedMessages(t *testing.T) {
	// At least 4 bytes so OpRename clears the min-length check and reaches the
	// NUL-separator split.
	renameSingleNul := append(make([]byte, unsafe.Sizeof(fusekernel.RenameIn{})), "abc\x00"...)

	tests := []struct {
		name    string
		opcode  uint32
		payload []byte
	}{
		{
			name:    "non-NUL-terminated OpLookup",
			opcode:  fusekernel.OpLookup,
			payload: []byte("Error12345"),
		},
		{
			name:    "embedded-NUL OpLookup",
			opcode:  fusekernel.OpLookup,
			payload: []byte("Error.log\x00junk\x00"),
		},
		{
			name:    "empty OpLookup",
			opcode:  fusekernel.OpLookup,
			payload: nil,
		},
		{
			name:    "single-NUL OpSymlink",
			opcode:  fusekernel.OpSymlink,
			payload: []byte("onlyone\x00"),
		},
		{
			name:    "single-NUL OpRename",
			opcode:  fusekernel.OpRename,
			payload: renameSingleNul,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var errBuf bytes.Buffer
			c, kernelFD := newTestConnection(t, log.New(&errBuf, "", 0))

			bad := buildInMessage(tc.opcode, 101, tc.payload)
			good := buildInMessage(fusekernel.OpLookup, 102, []byte("ok.log\x00"))
			for _, msg := range [][]byte{bad, good} {
				if _, err := syscall.Write(kernelFD, msg); err != nil {
					t.Fatalf("write msg: %v", err)
				}
			}

			ctx, op, err := c.ReadOp()
			if err != nil {
				t.Fatalf("ReadOp returned error: %v", err)
			}
			lookup, ok := op.(*fuseops.LookUpInodeOp)
			if !ok {
				t.Fatalf("got op %T, want *fuseops.LookUpInodeOp", op)
			}
			if lookup.Name != "ok.log" || lookup.OpContext.FuseID != 102 {
				t.Fatalf("got lookup %+v, want Name=ok.log FuseID=102", lookup)
			}

			wantReply := fusekernel.OutHeader{
				Len:    uint32(buffer.OutMessageHeaderSize),
				Error:  -int32(syscall.EIO),
				Unique: 101,
			}
			if got := readOutHeader(t, kernelFD); got != wantReply {
				t.Errorf("reply = %+v, want %+v", got, wantReply)
			}
			if errBuf.Len() == 0 {
				t.Errorf("expected malformed message to be logged")
			}

			if err := c.Reply(ctx, syscall.ENOENT); err != nil {
				t.Fatalf("Reply after recovery failed: %v", err)
			}
		})
	}
}

func TestReadOpMalformedForgetNoReply(t *testing.T) {
	var errBuf bytes.Buffer
	c, kernelFD := newTestConnection(t, log.New(&errBuf, "", 0))

	// Queue a malformed OpForget (no reply expected), followed by a malformed
	// OpLookup (reply expected) and a valid OpLookup.
	msgs := [][]byte{
		buildInMessage(fusekernel.OpForget, 201, []byte{1, 2}),
		buildInMessage(fusekernel.OpLookup, 202, []byte("truncated")),
		buildInMessage(fusekernel.OpLookup, 203, []byte("ok.log\x00")),
	}
	for _, msg := range msgs {
		if _, err := syscall.Write(kernelFD, msg); err != nil {
			t.Fatalf("write msg: %v", err)
		}
	}

	ctx, op, err := c.ReadOp()
	if err != nil {
		t.Fatalf("ReadOp returned error: %v", err)
	}
	lookup, ok := op.(*fuseops.LookUpInodeOp)
	if !ok || lookup.Name != "ok.log" || lookup.OpContext.FuseID != 203 {
		t.Fatalf("got op %T (%+v), want LookUpInodeOp Name=ok.log FuseID=203", op, op)
	}

	// The first reply on the socket must be for OpLookup 202, confirming no
	// reply was sent for OpForget 201.
	wantReply := fusekernel.OutHeader{
		Len:    uint32(buffer.OutMessageHeaderSize),
		Error:  -int32(syscall.EIO),
		Unique: 202,
	}
	if got := readOutHeader(t, kernelFD); got != wantReply {
		t.Errorf("first reply = %+v, want %+v", got, wantReply)
	}
	if errBuf.Len() == 0 {
		t.Errorf("expected malformed message to be logged")
	}

	if err := c.Reply(ctx, syscall.ENOENT); err != nil {
		t.Fatalf("Reply after recovery failed: %v", err)
	}
}

func TestReadOpMalformedInitReturnsError(t *testing.T) {
	c, kernelFD := newTestConnection(t, nil)

	msg := buildInMessage(fusekernel.OpInit, 1, []byte{1, 2})
	if _, err := syscall.Write(kernelFD, msg); err != nil {
		t.Fatalf("write msg: %v", err)
	}

	if _, _, err := c.ReadOp(); err == nil {
		t.Fatalf("ReadOp returned nil error for malformed OpInit, want error")
	}

	wantReply := fusekernel.OutHeader{
		Len:    uint32(buffer.OutMessageHeaderSize),
		Error:  -int32(syscall.EIO),
		Unique: 1,
	}
	if got := readOutHeader(t, kernelFD); got != wantReply {
		t.Errorf("reply = %+v, want %+v", got, wantReply)
	}
	if c.inMessages.Get() == nil {
		t.Errorf("inMsg was not returned to freelist")
	}
	if c.outMessages.Get() == nil {
		t.Errorf("outMsg was not returned to freelist")
	}
}
