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

package buffer

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"testing"
	"unsafe"

	"github.com/jacobsa/fuse/internal/fusekernel"
)

func TestInMessageInitPipeEOF(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	if err := pw.Close(); err != nil {
		t.Fatalf("pw.Close: %v", err)
	}
	m := NewInMessage(int(unsafe.Sizeof(fusekernel.InHeader{})))

	err = m.Init(pr)

	if !errors.Is(err, io.EOF) {
		t.Fatalf("Init() = %v, want io.EOF", err)
	}
}

func TestInMessageInitEmptyStorageNotEOF(t *testing.T) {
	if fusekernel.IsPlatformFuseT {
		t.Skip("ReadSingle requires at least 4 bytes of storage")
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	if err := pw.Close(); err != nil {
		t.Fatalf("pw.Close: %v", err)
	}
	m := NewInMessage(0)

	err = m.Init(pr)

	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("Init() = %v, want non-EOF error", err)
	}
}

func TestInMessageInitShortRead(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	if _, err := pw.Write([]byte{1, 2, 3}); err != nil {
		pw.Close()
		t.Fatalf("pw.Write: %v", err)
	}
	if err := pw.Close(); err != nil {
		t.Fatalf("pw.Close: %v", err)
	}
	m := NewInMessage(int(unsafe.Sizeof(fusekernel.InHeader{})))

	err = m.Init(pr)

	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("Init() = %v, want non-EOF short-read error", err)
	}
}

func TestInMessageInitValidHeader(t *testing.T) {
	const headerSize = unsafe.Sizeof(fusekernel.InHeader{})
	hdr := fusekernel.InHeader{
		Len:    uint32(headerSize),
		Opcode: 1,
		Unique: 42,
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	if err := binary.Write(pw, binary.NativeEndian, &hdr); err != nil {
		pw.Close()
		t.Fatalf("binary.Write: %v", err)
	}
	if err := pw.Close(); err != nil {
		t.Fatalf("pw.Close: %v", err)
	}
	m := NewInMessage(int(headerSize))

	err = m.Init(pr)

	if err != nil {
		t.Fatalf("Init() = %v, want nil", err)
	}
	if got := m.Header().Unique; got != 42 {
		t.Errorf("Header().Unique = %d, want 42", got)
	}
	if got := m.Len(); got != 0 {
		t.Errorf("Len() = %d, want 0", got)
	}
}
