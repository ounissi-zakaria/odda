// See ADR-0049.
package gojabind

import (
	"strings"

	"github.com/dop251/goja"
)

func JoinArgs(rt *goja.Runtime, args []goja.Value) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		parts = append(parts, argText(rt, a))
	}
	return strings.Join(parts, " ")
}

func argText(rt *goja.Runtime, a goja.Value) string {
	if o, ok := a.(*goja.Object); ok {
		if fn, ok := goja.AssertFunction(rt.Get("JSON").(*goja.Object).Get("stringify")); ok {
			if r, err := fn(goja.Undefined(), o); err == nil && r != nil {
				return r.String()
			}
		}
	}
	return a.String()
}

func Uint8Array(rt *goja.Runtime, b []byte) goja.Value {
	arr, err := rt.New(rt.Get("Uint8Array"), rt.ToValue(rt.NewArrayBuffer(b)))
	if err != nil {
		panic(rt.NewGoError(err))
	}
	return arr
}
