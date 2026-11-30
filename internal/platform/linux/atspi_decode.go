//go:build linux

package linux

import (
	"fmt"
	"strings"
)

// Decoders for AT-SPI reply bodies. godbus hands structs back as []any, and
// the numeric types vary by method (int32 for offsets, uint32 for states and
// roles), so every decoder accepts any integer type.

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case uint:
		return int(n), true
	case uint8:
		return int(n), true
	case uint16:
		return int(n), true
	case uint32:
		return int(n), true
	case uint64:
		return int(n), true
	}
	return 0, false
}

func one(body []any, method string) (any, error) {
	if len(body) != 1 {
		return nil, fmt.Errorf("%s: %d values in reply", method, len(body))
	}
	return body[0], nil
}

func decodeInt(v any, what string) (int, error) {
	n, ok := toInt(v)
	if !ok {
		return 0, fmt.Errorf("%s: unexpected type %T", what, v)
	}
	return n, nil
}

func decodeString(v any, what string) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s: unexpected type %T", what, v)
	}
	return s, nil
}

func decodeBool(v any, what string) (bool, error) {
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s: unexpected type %T", what, v)
	}
	return b, nil
}

func decodeStateSet(v any) (a11yStates, error) {
	words, ok := v.([]uint32)
	if !ok {
		return nil, fmt.Errorf("GetState: unexpected type %T", v)
	}
	return a11yStates(words), nil
}

func decodeStrings(v any, what string) ([]string, error) {
	l, ok := v.([]string)
	if !ok {
		return nil, fmt.Errorf("%s: unexpected type %T", what, v)
	}
	return l, nil
}

// decodeRefs decodes a(so): the reply of GetChildren. Null references (an
// object that vanished while the reply was built) are dropped.
func decodeRefs(v any) ([]a11yRef, error) {
	list, ok := v.([][]any)
	if !ok {
		return nil, fmt.Errorf("GetChildren: unexpected type %T", v)
	}
	out := make([]a11yRef, 0, len(list))
	for _, e := range list {
		if len(e) != 2 {
			continue
		}
		bus, ok1 := e[0].(string)
		path, ok2 := pathString(e[1])
		if !ok1 || !ok2 || bus == "" || path == "" || path == a11yNullPath {
			continue
		}
		out = append(out, a11yRef{Bus: bus, Path: path})
	}
	return out, nil
}

func pathString(v any) (string, bool) {
	switch p := v.(type) {
	case string:
		return p, true
	case fmt.Stringer:
		return p.String(), true
	}
	if s := fmt.Sprint(v); strings.HasPrefix(s, "/") {
		return s, true
	}
	return "", false
}

// decodeRect decodes the (iiii) reply of Component.GetExtents.
func decodeRect(v any) ([4]int, error) {
	var out [4]int
	st, ok := v.([]any)
	if !ok || len(st) != 4 {
		return out, fmt.Errorf("GetExtents: unexpected reply %T", v)
	}
	for i, x := range st {
		n, ok := toInt(x)
		if !ok {
			return out, fmt.Errorf("GetExtents: unexpected element type %T", x)
		}
		out[i] = n
	}
	return out, nil
}
