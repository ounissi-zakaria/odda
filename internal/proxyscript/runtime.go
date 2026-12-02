// See ADR-0018.
package proxyscript

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/dop251/goja"

	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/httpx"
)

func (s *script) installHostAPI(m *Manager) {
	vm := s.vm
	logObj := vm.NewObject()
	for _, level := range []string{"debug", "info", "warn", "error"} {
		logObj.Set(level, func(call goja.FunctionCall) goja.Value {
			m.logf("%s proxy-script '%s': %s", strings.ToUpper(level), s.name, s.joinArgs(call.Arguments))
			return goja.Undefined()
		})
	}
	vm.Set("log", logObj)
	fs := vm.NewObject()
	fs.Set("read", func(call goja.FunctionCall) goja.Value {
		data, err := os.ReadFile(call.Argument(0).String())
		if err != nil {
			panic(vm.NewGoError(err))
		}
		return vm.ToValue(string(data))
	})
	vm.Set("fs", fs)
}

func (s *script) joinArgs(args []goja.Value) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if o, ok := a.(*goja.Object); ok {
			parts = append(parts, s.stringify(o))
		} else {
			parts = append(parts, a.String())
		}
	}
	return strings.Join(parts, " ")
}

func (s *script) stringify(o *goja.Object) string {
	if fn, ok := goja.AssertFunction(s.vm.Get("JSON").(*goja.Object).Get("stringify")); ok {
		if r, err := fn(goja.Undefined(), o); err == nil && r != nil {
			return r.String()
		}
	}
	return o.String()
}

func (s *script) accessor(o *goja.Object, name string, get func() goja.Value, set func(goja.Value)) {
	vm := s.vm
	var setter goja.Value
	if set != nil {
		setter = vm.ToValue(func(call goja.FunctionCall) goja.Value {
			set(call.Argument(0))
			return goja.Undefined()
		})
	}
	o.DefineAccessorProperty(name, vm.ToValue(func(goja.FunctionCall) goja.Value { return get() }), setter, goja.FLAG_TRUE, goja.FLAG_TRUE)
}

func (s *script) stringOrNull(v string) goja.Value {
	if v == "" {
		return goja.Null()
	}
	return s.vm.ToValue(v)
}

func (s *script) uint8Array(b []byte) goja.Value {
	ab := s.vm.NewArrayBuffer(append([]byte(nil), b...))
	arr, err := s.vm.New(s.vm.Get("Uint8Array"), s.vm.ToValue(ab))
	if err != nil {
		panic(s.vm.NewGoError(err))
	}
	return arr
}

func (s *script) bytesFromValue(v goja.Value) ([]byte, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}
	var b []byte
	if err := s.vm.ExportTo(v, &b); err == nil {
		return b, nil
	}
	if str, ok := v.(goja.String); ok {
		return []byte(str.String()), nil
	}
	return nil, errors.New("expected bytes (Uint8Array) or a string")
}

func (s *script) buildFlow(ex *exchange.Exchange) *goja.Object {
	flow := s.vm.NewObject()
	flow.Set("request", s.buildRequest(ex))
	s.accessor(flow, "response", func() goja.Value {
		if ex.Response == nil {
			return goja.Null()
		}
		return s.buildResponse(ex)
	}, nil)
	flow.Set("metadata", s.vm.ToValue(ex.Metadata))
	s.accessor(flow, "clientAddr", func() goja.Value { return s.stringOrNull(ex.ClientAddr) }, nil)
	s.accessor(flow, "serverAddr", func() goja.Value { return s.stringOrNull(ex.ServerAddr) }, nil)
	s.accessor(flow, "browserId", func() goja.Value {
		if ex.BrowserID == nil {
			return goja.Null()
		}
		return s.vm.ToValue(*ex.BrowserID)
	}, nil)
	s.accessor(flow, "error", func() goja.Value {
		if ex.Err == nil {
			return goja.Null()
		}
		return s.vm.ToValue(ex.Err.Error())
	}, func(v goja.Value) {
		ex.Err = errors.New(v.String())
	})
	s.accessor(flow, "websocket", func() goja.Value { return s.vm.ToValue(ex.WS) }, nil)
	flow.Set("respond", func(call goja.FunctionCall) goja.Value {
		status := http.StatusOK
		if v := call.Argument(0); !goja.IsUndefined(v) && !goja.IsNull(v) {
			n := v.ToInteger()
			if n < 100 || n > 599 {
				panic(s.vm.NewTypeError("respond: status must be an integer between 100 and 599"))
			}
			status = int(n)
		}
		headers := httpx.Headers{}
		if v := call.Argument(1); !goja.IsUndefined(v) && !goja.IsNull(v) {
			if err := s.headersFromValue(v, &headers); err != nil {
				panic(s.vm.NewTypeError("respond: %v", err))
			}
		}
		body, err := s.bytesFromValue(call.Argument(2))
		if err != nil {
			panic(s.vm.NewTypeError("respond: body: %v", err))
		}
		if body == nil {
			body = []byte{}
		}
		headers.Set("Content-Length", strconv.Itoa(len(body)))
		ex.Response = &httpx.Response{Version: "HTTP/1.1", StatusCode: status, Reason: http.StatusText(status), Headers: headers, Body: body}
		return goja.Undefined()
	})
	return flow
}

func (s *script) headersFromValue(v goja.Value, out *httpx.Headers) error {
	obj, ok := v.(*goja.Object)
	if !ok {
		return errors.New("headers must be an object or an array of [name, value] pairs")
	}
	exp := obj.Export()
	switch h := exp.(type) {
	case []any:
		for _, item := range h {
			pair, ok := item.([]any)
			if !ok || len(pair) != 2 {
				return errors.New("headers must be an object or an array of [name, value] pairs")
			}
			out.Add(fmt.Sprint(pair[0]), fmt.Sprint(pair[1]))
		}
		return nil
	case map[string]any:
		for _, key := range obj.Keys() {
			val := obj.Get(key)
			if arr, ok := val.Export().([]any); ok {
				for _, e := range arr {
					out.Add(key, fmt.Sprint(e))
				}
				continue
			}
			out.Add(key, val.String())
		}
		return nil
	}
	return errors.New("headers must be an object or an array of [name, value] pairs")
}

func (s *script) addMessageProps(o *goja.Object, headers *httpx.Headers, body *[]byte, version string, decode func() string, setText func(string)) {
	s.accessor(o, "httpVersion", func() goja.Value { return s.vm.ToValue(version) }, nil)
	s.accessor(o, "headers", func() goja.Value { return s.buildHeaders(headers) }, nil)
	s.accessor(o, "body", func() goja.Value { return s.uint8Array(*body) }, func(v goja.Value) {
		b, err := s.bytesFromValue(v)
		if err != nil {
			panic(s.vm.NewTypeError("body: %v", err))
		}
		*body = b
		headers.Set("Content-Length", strconv.Itoa(len(b)))
		headers.Remove("Transfer-Encoding")
	})
	s.accessor(o, "text", func() goja.Value { return s.vm.ToValue(decode()) }, func(v goja.Value) { setText(v.String()) })
}

func (s *script) buildRequest(ex *exchange.Exchange) *goja.Object {
	req := ex.Request
	o := s.vm.NewObject()
	s.accessor(o, "method", func() goja.Value { return s.vm.ToValue(req.Method) }, func(v goja.Value) {
		if m := strings.ToUpper(v.String()); m != "" {
			req.Method = m
		}
	})
	s.accessor(o, "url", func() goja.Value { return s.buildURL(ex) }, nil)
	s.addMessageProps(o, &req.Headers, &req.Body, req.Version, func() string { return req.Text() }, req.SetText)
	return o
}

func (s *script) buildResponse(ex *exchange.Exchange) *goja.Object {
	resp := ex.Response
	o := s.vm.NewObject()
	s.accessor(o, "method", func() goja.Value { return s.vm.ToValue(ex.Request.Method) }, nil)
	s.accessor(o, "url", func() goja.Value { return s.buildURL(ex) }, nil)
	s.accessor(o, "statusCode", func() goja.Value { return s.vm.ToValue(resp.StatusCode) }, func(v goja.Value) {
		n := v.ToInteger()
		if n < 100 || n > 599 {
			panic(s.vm.NewTypeError("statusCode must be an integer between 100 and 599"))
		}
		resp.StatusCode = int(n)
	})
	s.accessor(o, "reason", func() goja.Value { return s.vm.ToValue(resp.Reason) }, func(v goja.Value) { resp.Reason = v.String() })
	s.addMessageProps(o, &resp.Headers, &resp.Body, resp.Version, func() string { return resp.Text() }, resp.SetText)
	return o
}

func (s *script) buildHeaders(h *httpx.Headers) *goja.Object {
	vm := s.vm
	o := vm.NewObject()
	o.Set("get", func(call goja.FunctionCall) goja.Value {
		if v, ok := h.Get(call.Argument(0).String()); ok {
			return vm.ToValue(v)
		}
		return goja.Undefined()
	})
	o.Set("getAll", func(call goja.FunctionCall) goja.Value {
		vals := h.GetAll(call.Argument(0).String())
		return vm.ToValue(toAnySlice(vals))
	})
	o.Set("has", func(call goja.FunctionCall) goja.Value { return vm.ToValue(h.Has(call.Argument(0).String())) })
	o.Set("set", func(call goja.FunctionCall) goja.Value {
		h.Set(call.Argument(0).String(), call.Argument(1).String())
		return goja.Undefined()
	})
	o.Set("add", func(call goja.FunctionCall) goja.Value {
		h.Add(call.Argument(0).String(), call.Argument(1).String())
		return goja.Undefined()
	})
	o.Set("remove", func(call goja.FunctionCall) goja.Value {
		h.Remove(call.Argument(0).String())
		return goja.Undefined()
	})
	o.Set("keys", func(goja.FunctionCall) goja.Value {
		names := make([]any, 0, len(*h))
		for _, f := range *h {
			names = append(names, f.Name)
		}
		return vm.ToValue(names)
	})
	o.Set("items", func(goja.FunctionCall) goja.Value {
		items := make([]any, 0, len(*h))
		for _, f := range *h {
			items = append(items, []any{f.Name, f.Value})
		}
		return vm.ToValue(items)
	})
	s.accessor(o, "length", func() goja.Value { return vm.ToValue(len(*h)) }, nil)
	return o
}

func toAnySlice(vals []string) []any {
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = v
	}
	return out
}

func (s *script) buildURL(ex *exchange.Exchange) *goja.Object {
	vm := s.vm
	req := ex.Request
	o := vm.NewObject()
	s.accessor(o, "scheme", func() goja.Value { return vm.ToValue(ex.Scheme) }, func(v goja.Value) {
		if sch := strings.ToLower(v.String()); sch == "http" || sch == "https" {
			ex.Scheme = sch
			req.Scheme = sch
		}
	})
	s.accessor(o, "host", func() goja.Value { return vm.ToValue(req.Host) }, func(v goja.Value) {
		if h := v.String(); h != "" {
			req.Host = h
		}
	})
	s.accessor(o, "port", func() goja.Value { return vm.ToValue(req.Port) }, func(v goja.Value) {
		n := v.ToInteger()
		if n < 0 || n > 65535 {
			panic(vm.NewTypeError("port must be an integer between 0 and 65535"))
		}
		req.Port = int(n)
	})
	s.accessor(o, "path", func() goja.Value { return vm.ToValue(pathPart(req)) }, func(v goja.Value) {
		p := v.String()
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		req.Target = p + querySuffix(req)
	})
	s.accessor(o, "query", func() goja.Value { return s.queryObject(queryPart(req)) }, func(v goja.Value) {
		q, err := s.queryFromValue(v)
		if err != nil {
			panic(vm.NewTypeError("query: %v", err))
		}
		req.Target = pathPart(req) + q
	})
	return o
}

func pathPart(req *httpx.Request) string {
	p, _, _ := strings.Cut(req.Path(), "?")
	return p
}

func queryPart(req *httpx.Request) string {
	_, q, _ := strings.Cut(req.Path(), "?")
	return q
}

func querySuffix(req *httpx.Request) string {
	if q := queryPart(req); q != "" {
		return "?" + q
	}
	return ""
}

func (s *script) queryObject(q string) goja.Value {
	obj := s.vm.NewObject()
	seen := map[string]bool{}
	for _, part := range strings.Split(q, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		key, err := url.QueryUnescape(strings.ReplaceAll(k, "+", " "))
		if err != nil {
			continue
		}
		val, err := url.QueryUnescape(strings.ReplaceAll(v, "+", " "))
		if err != nil || seen[key] {
			continue
		}
		seen[key] = true
		obj.Set(key, val)
	}
	return obj
}

func (s *script) queryFromValue(v goja.Value) (string, error) {
	if str, ok := v.(goja.String); ok {
		if str.String() == "" {
			return "", nil
		}
		return "?" + str.String(), nil
	}
	obj, ok := v.(*goja.Object)
	if !ok {
		return "", errors.New("expected an object or a query string")
	}
	vals := url.Values{}
	for _, key := range obj.Keys() {
		switch x := obj.Get(key).Export().(type) {
		case []any:
			for _, e := range x {
				vals.Add(key, fmt.Sprint(e))
			}
		default:
			vals.Add(key, obj.Get(key).String())
		}
	}
	if encoded := vals.Encode(); encoded != "" {
		return "?" + encoded, nil
	}
	return "", nil
}

func (s *script) buildWSMessage(msg *exchange.WSMessage) *goja.Object {
	o := s.vm.NewObject()
	o.Set("from", msg.From)
	o.Set("type", msg.Opcode)
	s.accessor(o, "content", func() goja.Value { return s.uint8Array(contentBytes(msg)) }, func(goja.Value) {
		panic(s.vm.NewTypeError("message.content is read-only: the websocket_message hook observes messages"))
	})
	s.accessor(o, "text", func() goja.Value {
		if msg.Opcode != "text" {
			return goja.Null()
		}
		return s.vm.ToValue(msg.Content)
	}, func(goja.Value) {
		panic(s.vm.NewTypeError("message.text is read-only: the websocket_message hook observes messages"))
	})
	s.accessor(o, "isText", func() goja.Value { return s.vm.ToValue(msg.Opcode == "text") }, nil)
	return o
}

func contentBytes(msg *exchange.WSMessage) []byte {
	if msg.Opcode == "binary" {
		out := make([]byte, 0, len(msg.Content))
		for _, r := range msg.Content {
			if r > 0xFF {
				out = append(out, '?')
			} else {
				out = append(out, byte(r))
			}
		}
		return out
	}
	return []byte(msg.Content)
}
