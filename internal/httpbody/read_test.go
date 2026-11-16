package httpbody_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/iotest"

	"github.com/tfukaza/zenloop/internal/httpbody"
)

func TestReadBoundsAndUntrustedLength(t *testing.T) {
	for _, length := range []int64{-1, 0, 2, 4096, 32 << 20} {
		for _, limit := range []int64{0, 3, 4, 5, 1024} {
			reader := bytes.NewReader([]byte{0, 255, 128, 10})
			got, err := httpbody.Read(iotest.OneByteReader(reader), limit, length)
			want := []byte{0, 255, 128, 10}[:min(limit+1, 4)]
			if err != nil || !bytes.Equal(got, want) || reader.Len() != 4-len(want) {
				t.Fatalf("length=%d limit=%d got=%v unread=%d err=%v", length, limit, got, reader.Len(), err)
			}
		}
	}
}

func TestReadFinalBytesAndError(t *testing.T) {
	failure := errors.New("read failure")
	for _, final := range []error{failure, io.ErrUnexpectedEOF, io.EOF} {
		got, err := httpbody.Read(&finalReader{[]byte("data"), final}, 10, 4)
		if !bytes.Equal(got, []byte("data")) || final != io.EOF && !errors.Is(err, final) || final == io.EOF && err != nil {
			t.Fatalf("got=%q err=%v final=%v", got, err, final)
		}
	}
}

func TestReadGrowthAndHugeHint(t *testing.T) {
	want := bytes.Repeat([]byte{0, 255, 'x'}, 40000)
	for _, length := range []int64{-1, 1, int64(len(want)), 1<<63 - 1} {
		got, err := httpbody.Read(bytes.NewReader(want), int64(len(want)), length)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("growth with length=%d: got %d bytes, err=%v", length, len(got), err)
		}
	}
	got, err := httpbody.Read(bytes.NewReader(nil), 32<<20, 1<<63-1)
	if err != nil || len(got) != 0 || cap(got) > 64<<10+1 {
		t.Fatalf("huge hint eagerly allocated %d bytes: %v", cap(got), err)
	}
}

func TestReadRejectsInvalidLimits(t *testing.T) {
	for _, limit := range []int64{-1, 1<<63 - 1} {
		if _, err := httpbody.Read(bytes.NewReader(nil), limit, -1); err == nil {
			t.Fatalf("accepted limit %d", limit)
		}
	}
}

type finalReader struct {
	data []byte
	err  error
}

func (r *finalReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, r.err
	}
	return n, nil
}

func BenchmarkRead(b *testing.B) {
	for _, size := range []int{256, 16384, 1 << 20} {
		data := bytes.Repeat([]byte("x"), size)
		for _, known := range []bool{false, true} {
			name := "unknown"
			length := int64(-1)
			if known {
				name = "known"
				length = int64(size)
			}
			for _, implementation := range []string{"bounded", "stdlib"} {
				b.Run(fmt.Sprintf("%s/%s/%d", implementation, name, size), func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(size))
					for b.Loop() {
						var got []byte
						var err error
						if implementation == "bounded" {
							got, err = httpbody.Read(bytes.NewReader(data), 32<<20, length)
						} else {
							got, err = io.ReadAll(io.LimitReader(bytes.NewReader(data), 32<<20+1))
						}
						if err != nil || len(got) != size {
							b.Fatal("read failed")
						}
					}
				})
			}
		}
	}
}
