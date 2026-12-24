// Package jsonlist writes long lists as JSON without building them in memory.
package jsonlist

import (
	"encoding/json"
	"io"
)

// Write writes a JSON array of n values, encoding one at a time, between prefix and suffix.
func Write(w io.Writer, prefix string, n int, value func(int) any, suffix string) error {
	if _, err := io.WriteString(w, prefix+"["); err != nil {
		return err
	}
	for i := range n {
		data, err := json.Marshal(value(i))
		if err != nil {
			return err
		}
		if i > 0 {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "]"+suffix+"\n")
	return err
}
