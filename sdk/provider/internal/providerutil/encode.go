package providerutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/tfukaza/zenloop/sdk/model"
)

// Body is a frozen JSON request. Payload segments share immutable model storage;
// each Reader has independent position and retains its segments for its lifetime.
type Body struct {
	parts  []string
	length int64
}

// Len returns the encoded byte length, including the final newline.
func (b *Body) Len() int64 { return b.length }

// Reader opens an independent request body, including for redirect replay.
func (b *Body) Reader() io.ReadCloser { return &bodyReader{body: b} }

type bodyReader struct {
	body         *Body
	part, offset int
}

func (r *bodyReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if r.body == nil {
		return 0, io.EOF
	}
	total := 0
	for len(dst) > 0 && r.part < len(r.body.parts) {
		part := r.body.parts[r.part]
		n := copy(dst, part[r.offset:])
		total += n
		dst = dst[n:]
		r.offset += n
		if r.offset == len(part) {
			r.part++
			r.offset = 0
		}
	}
	if total == 0 {
		return 0, io.EOF
	}
	return total, nil
}
func (r *bodyReader) Close() error { return nil }

// Encode merges frozen options and validates a request before producing its
// shared body. Prepared text and native JSON are never re-encoded or flattened.
func Encode(fields map[string]any, options map[string]json.RawMessage) (*Body, error) {
	for key, value := range options {
		fields[key] = value
	}
	encoder := requestEncoder{active: make(map[containerID]bool)}
	if err := encoder.value(fields); err != nil {
		return nil, err
	}
	encoder.pending.WriteByte('\n')
	encoder.flush()
	return &encoder.body, nil
}

type containerID struct {
	kind    reflect.Kind
	pointer uintptr
	length  int
}
type requestEncoder struct {
	body    Body
	pending strings.Builder
	active  map[containerID]bool
}

func (e *requestEncoder) flush() {
	if e.pending.Len() == 0 {
		return
	}
	e.borrow(e.pending.String())
	e.pending.Reset()
}
func (e *requestEncoder) borrow(value string) {
	if len(value) == 0 {
		return
	}
	e.body.parts = append(e.body.parts, value)
	e.body.length += int64(len(value))
}
func (e *requestEncoder) ordinary(value any) error {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return err
	}
	e.pending.Write(bytes.TrimSuffix(encoded.Bytes(), []byte{'\n'}))
	return nil
}
func (e *requestEncoder) enter(value any, length int) (func(), error) {
	v := reflect.ValueOf(value)
	id := containerID{v.Kind(), v.Pointer(), length}
	if e.active[id] {
		return nil, errors.New("cyclic provider request")
	}
	e.active[id] = true
	return func() { delete(e.active, id) }, nil
}
func (e *requestEncoder) value(value any) error {
	switch value := value.(type) {
	case model.PreparedText:
		e.flush()
		for part := range value.JSONParts() {
			e.borrow(part)
		}
		return nil
	case model.JSON:
		if !value.Valid() {
			return errors.New("invalid native JSON in provider request")
		}
		if value.Len() == 0 {
			e.pending.WriteString("null")
			return nil
		}
		e.flush()
		e.borrow(value.String())
		return nil
	case map[string]any:
		if value == nil {
			e.pending.WriteString("null")
			return nil
		}
		leave, err := e.enter(value, len(value))
		if err != nil {
			return err
		}
		defer leave()
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		e.pending.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				e.pending.WriteByte(',')
			}
			if err := e.ordinary(key); err != nil {
				return err
			}
			e.pending.WriteByte(':')
			if err := e.value(value[key]); err != nil {
				return err
			}
		}
		e.pending.WriteByte('}')
		return nil
	case []any:
		if value == nil {
			e.pending.WriteString("null")
			return nil
		}
		leave, err := e.enter(value, len(value))
		if err != nil {
			return err
		}
		defer leave()
		e.pending.WriteByte('[')
		for i, entry := range value {
			if i > 0 {
				e.pending.WriteByte(',')
			}
			if err := e.value(entry); err != nil {
				return err
			}
		}
		e.pending.WriteByte(']')
		return nil
	default:
		return e.ordinary(value)
	}
}
