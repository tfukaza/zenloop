package model

import (
	"encoding/json"
	"io"
	"iter"
	"slices"
)

// List is a frozen sequence of immutable values. Its zero value is empty.
type List[T any] struct{ values []T }

// NewList freezes sequence order. Elements must themselves be immutable.
func NewList[T any](values []T) List[T] { return List[T]{slices.Clone(values)} }

// Len returns the number of values.
func (l List[T]) Len() int { return len(l.values) }

// At returns a value at an index, with the same bounds rules as a slice.
func (l List[T]) At(i int) T { return l.values[i] }

// All iterates the sequence in order.
func (l List[T]) All() iter.Seq2[int, T] {
	return func(yield func(int, T) bool) {
		for i, v := range l.values {
			if !yield(i, v) {
				return
			}
		}
	}
}

// Slice returns a read-only subsequence using slice bounds rules.
func (l List[T]) Slice(start, end int) List[T] { return List[T]{l.values[start:end]} }

// MarshalJSON encodes the immutable sequence without exposing its storage.
func (l List[T]) MarshalJSON() ([]byte, error) { return json.Marshal(l.values) }

// JSON retains exact JSON bytes as immutable text. Zero means an absent value.
// Construction retains invalid syntax; consumers decide whether to reject it.
type JSON struct {
	text    string
	present bool
	valid   bool
}

// NewJSON freezes raw bytes, distinguishing a nil value from present empty data.
func NewJSON(raw []byte) JSON {
	if raw == nil {
		return JSON{}
	}
	return JSON{text: string(raw), present: true, valid: json.Valid(raw)}
}

// Len returns the raw byte length.
func (v JSON) Len() int { return len(v.text) }

// String returns the exact raw JSON text.
func (v JSON) String() string { return v.text }

// Equal compares exact presence and bytes.
func (v JSON) Equal(other JSON) bool { return v == other }

// Decode decodes the retained JSON without exposing its storage.
func (v JSON) Decode(dst any) error { return json.Unmarshal([]byte(v.text), dst) }

// WriteTo writes raw JSON to a writer.
func (v JSON) WriteTo(w io.Writer) (int64, error) {
	n, e := io.WriteString(w, v.text)
	return int64(n), e
}

// MarshalJSON returns independently owned encoding bytes.
func (v JSON) MarshalJSON() ([]byte, error) {
	if !v.present {
		return []byte("null"), nil
	}
	return []byte(v.text), nil
}
func (v JSON) input() json.RawMessage {
	if !v.present {
		return nil
	}
	return json.RawMessage(v.text)
}

// Present distinguishes an absent JSON value from present empty data.
func (v JSON) Present() bool { return v.present }

// UnmarshalJSON replaces this value with owned immutable JSON.
func (v *JSON) UnmarshalJSON(raw []byte) error { *v = NewJSON(raw); return nil }

// Valid reports whether this value can be written as JSON; absent values encode as null.
func (v JSON) Valid() bool { return !v.present || v.valid }
