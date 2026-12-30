package types

import "encoding/json"

// Field tells a JSON field that is null from one that was not sent.
type Field[T any] struct {
	Sent  bool
	Value T
}

func (f *Field[T]) UnmarshalJSON(raw []byte) error {
	f.Sent = true
	return json.Unmarshal(raw, &f.Value)
}

// Pointer returns nil for a field that was not sent.
func (f *Field[T]) Pointer() *T {
	if !f.Sent {
		return nil
	}
	return &f.Value
}
