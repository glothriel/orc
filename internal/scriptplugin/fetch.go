package scriptplugin

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/dop251/goja"
)

// fetchRequest is the request a script's fetch(proxy, path, opts) describes.
type fetchRequest struct {
	proxy   string
	path    string
	method  string
	headers map[string]string
	body    string
}

// parseFetchArgs reads the arguments of fetch(proxy, path, opts).
func parseFetchArgs(call goja.FunctionCall) (fetchRequest, error) {
	r := fetchRequest{method: http.MethodGet}
	proxy, ok := call.Argument(0).Export().(string)
	if !ok || proxy == "" {
		return r, fmt.Errorf("fetch: the proxy must be a name")
	}
	path, ok := call.Argument(1).Export().(string)
	if !ok || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return r, fmt.Errorf("fetch: the path must start with a single /")
	}
	r.proxy, r.path = proxy, path
	if opts, ok := call.Argument(2).Export().(map[string]any); ok {
		for k, v := range opts {
			switch k {
			case "method":
				m, ok := v.(string)
				if !ok || m == "" {
					return r, fmt.Errorf("fetch: method must be a string")
				}
				r.method = strings.ToUpper(m)
			case "body":
				b, ok := v.(string)
				if !ok {
					return r, fmt.Errorf("fetch: body must be a string")
				}
				r.body = b
			case "headers":
				hs, ok := v.(map[string]any)
				if !ok {
					return r, fmt.Errorf("fetch: headers must be an object")
				}
				r.headers = map[string]string{}
				for hk, hv := range hs {
					s, ok := hv.(string)
					if !ok {
						return r, fmt.Errorf("fetch: header %q must be a string", hk)
					}
					r.headers[hk] = s
				}
			default:
				return r, fmt.Errorf("fetch: unknown option %q (known: method, headers, body)", k)
			}
		}
	}
	return r, nil
}

// readFetchBody reads a response body up to maxFetchBody.
func readFetchBody(resp *http.Response) (string, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBody+1))
	if err != nil {
		return "", fmt.Errorf("fetch: read the response: %w", err)
	}
	if len(b) > maxFetchBody {
		return "", fmt.Errorf("fetch: the response is larger than %d bytes", maxFetchBody)
	}
	return string(b), nil
}

// fetchResponse builds the {status, headers, text(), json()} object of a
// response; headers are lower-cased and hold the first value of each.
func fetchResponse(rt *goja.Runtime, status int, header http.Header, body string) goja.Value {
	headers := map[string]any{}
	for k, vs := range header {
		if len(vs) > 0 {
			headers[strings.ToLower(k)] = vs[0]
		}
	}
	o := rt.NewObject()
	_ = o.Set("status", status)
	_ = o.Set("headers", headers)
	_ = o.Set("text", func(goja.FunctionCall) goja.Value { return rt.ToValue(body) })
	_ = o.Set("json", func(goja.FunctionCall) goja.Value {
		parse, ok := goja.AssertFunction(rt.Get("JSON").ToObject(rt).Get("parse"))
		if !ok {
			panic(rt.NewGoError(fmt.Errorf("JSON.parse is missing")))
		}
		v, err := parse(goja.Undefined(), rt.ToValue(body))
		if err != nil {
			panic(err)
		}
		return v
	})
	return o
}

// settled returns a promise already resolved with v, or rejected with err.
func settled(rt *goja.Runtime, v goja.Value, err error) goja.Value {
	p, resolve, reject := rt.NewPromise()
	if err != nil {
		_ = reject(rt.NewGoError(err))
	} else {
		_ = resolve(v)
	}
	return rt.ToValue(p)
}
