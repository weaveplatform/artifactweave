package host

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/dop251/goja"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

// maxRandomBytes is JFrog's randomBytes cap; errRandomTooLarge's text
// names it.
const maxRandomBytes = 4096

// The errors the members throw, with JFrog's texts where it documents one.
var (
	errRandomSize     = errors.New("crypto.randomBytes size must be a positive integer")
	errRandomTooLarge = errors.New("crypto.randomBytes size cannot exceed 4096 bytes")
	// errState prefixes a state limit's refusal with the member it came
	// from [I].
	errState = errors.New("context.state")
)

// object returns a plain object with the given members, set in name order
// so a script that lists them sees the same order every time.
func (x *execution) object(members map[string]any) *goja.Object {
	o := x.vm.NewObject()
	for _, k := range slices.Sorted(maps.Keys(members)) {
		_ = o.Set(k, members[k]) // a fresh object has no setter or frozen member
	}
	return o
}

// platformToken is the getter of context.platformToken: a blocking call
// the server answers by issuing the token on first use; the helper keeps it
// for the execution.
func (x *execution) platformToken(goja.FunctionCall) goja.Value {
	if x.token == nil {
		v := x.callSync(runctx.ServiceToken, "get", nil)
		if goja.IsUndefined(v) {
			return v
		}
		x.token = v
	}
	return x.token
}

// newClients builds context.clients: platformHttp, with JFrog's
// PlatformHttpClient methods [J], and axios, with the AxiosInstance methods
// JFrog's types pick and the *AndForget methods [J].
func (x *execution) newClients() *goja.Object {
	p := func(method string, hasData bool) func(goja.FunctionCall) goja.Value {
		return func(call goja.FunctionCall) goja.Value {
			// get(endpoint, headers) and delete(endpoint, headers);
			// post, put and patch (endpoint, data, headers).
			endpoint, data, headers := call.Argument(0), goja.Undefined(), call.Argument(1)
			if hasData {
				data, headers = call.Argument(1), call.Argument(2)
			}
			return x.platformCall(x.vm.ToValue(method), endpoint, headers, data)
		}
	}
	platform := x.object(map[string]any{
		"get": p("GET", false), "delete": p("DELETE", false),
		"post": p("POST", true), "put": p("PUT", true), "patch": p("PATCH", true),
		// request(method, endpoint, headers, data), the order of JFrog's
		// type definitions [J]; its documentation page omits endpoint.
		"request": func(call goja.FunctionCall) goja.Value {
			return x.platformCall(call.Argument(0), call.Argument(1), call.Argument(2), call.Argument(3))
		},
	})
	axios := x.vm.NewObject()
	for _, forget := range []bool{false, true} {
		suffix := ""
		if forget {
			suffix = "AndForget"
		}
		for _, m := range []string{"get", "delete", "head"} {
			_ = axios.Set(m+suffix, func(call goja.FunctionCall) goja.Value {
				return x.axiosCall(x.axiosConfig(call.Argument(1), m, call.Argument(0), nil), forget)
			})
		}
		for _, m := range []string{"post", "put", "patch"} {
			_ = axios.Set(m+suffix, func(call goja.FunctionCall) goja.Value {
				return x.axiosCall(x.axiosConfig(call.Argument(2), m, call.Argument(0), call.Argument(1)), forget)
			})
		}
		_ = axios.Set("request"+suffix, func(call goja.FunctionCall) goja.Value {
			return x.axiosCall(x.axiosConfig(call.Argument(0), "", nil, nil), forget)
		})
	}
	return x.object(map[string]any{"platformHttp": platform, "axios": axios})
}

// platformCall sends one platformHttp request. It resolves with
// {status, headers, data} and rejects a status of 400 or more with a
// PlatformHttpClientError {message, status}, as JFrog documents [D].
func (x *execution) platformCall(method, endpoint, headers, data goja.Value) goja.Value {
	args := []goja.Value{method, endpoint, headers, data}
	return x.callAsyncWith(runctx.ServicePlatform, "request", args, true, func(r *sandbox.Reply) (goja.Value, error) {
		v, err := x.fromReply(r)
		if err != nil {
			return nil, err
		}
		res := v.ToObject(x.vm)
		_ = res.Delete("statusText")
		status := res.Get("status").ToInteger()
		if status < 400 {
			return res, nil
		}
		e := x.newError(fmt.Sprintf("Request failed with status code %d", status))
		_ = e.Set("status", status)
		return nil, &rejection{value: e}
	})
}

// axiosConfig builds the request config of an axios call from its config
// argument, and the method, URL and data its shorthand form gives.
func (x *execution) axiosConfig(arg goja.Value, method string, url, data goja.Value) *goja.Object {
	c := x.vm.NewObject()
	if obj, ok := arg.(*goja.Object); ok {
		for _, k := range obj.Keys() {
			_ = c.Set(k, obj.Get(k))
		}
	}
	if method != "" {
		_ = c.Set("method", method)
	}
	if url != nil {
		_ = c.Set("url", url)
	}
	if data != nil {
		_ = c.Set("data", data)
	}
	return c
}

// axiosCall sends one axios request. The config's members that cross to the
// server are copied, so a function in it (validateStatus) stays in the
// helper and is applied here: by default a status outside 2xx rejects with
// an AxiosError carrying response, as axios does [D]. A forget call
// resolves with undefined once the server has scheduled the request, and is
// not counted as a pending operation, so a script need not await it.
func (x *execution) axiosCall(config *goja.Object, forget bool) goja.Value {
	sent := x.vm.NewObject()
	for _, k := range []string{"method", "url", "headers", "params", "data", "timeout"} {
		if v := config.Get(k); v != nil && !goja.IsUndefined(v) {
			_ = sent.Set(k, v)
		}
	}
	if forget {
		return x.callAsyncWith(runctx.ServiceAxios, "forget", []goja.Value{sent}, false,
			func(r *sandbox.Reply) (goja.Value, error) {
				if _, err := x.fromReply(r); err != nil {
					return nil, err
				}
				return goja.Undefined(), nil
			})
	}
	return x.callAsyncWith(runctx.ServiceAxios, "request", []goja.Value{sent}, true, func(r *sandbox.Reply) (goja.Value, error) {
		v, err := x.fromReply(r)
		if err != nil {
			return nil, err
		}
		res := v.ToObject(x.vm)
		_ = res.Set("config", config)
		status := res.Get("status")
		ok := status.ToInteger() >= 200 && status.ToInteger() < 300
		if validate := config.Get("validateStatus"); validate != nil && !goja.IsUndefined(validate) {
			fn, isFn := goja.AssertFunction(validate)
			switch {
			case isFn:
				out, err := fn(goja.Undefined(), status)
				if err != nil {
					return nil, err //nolint:wrapcheck // the script's own exception
				}
				ok = out.ToBoolean()
			case goja.IsNull(validate):
				ok = true
			}
		}
		if ok {
			return res, nil
		}
		e := x.newError(fmt.Sprintf("Request failed with status code %d", status.ToInteger()))
		code := "ERR_BAD_REQUEST"
		if status.ToInteger() >= 500 {
			code = "ERR_BAD_RESPONSE"
		}
		for k, v := range map[string]any{
			"name": "AxiosError", "code": code, "status": status, "response": res, "config": config, "isAxiosError": true,
		} {
			_ = e.Set(k, v)
		}
		return nil, &rejection{value: e}
	})
}

// newError returns a new Error with msg, from the Error captured before the
// program ran.
func (x *execution) newError(msg string) *goja.Object {
	e, err := x.vm.New(x.errorCtor, x.vm.ToValue(msg))
	if err != nil {
		// Unreachable: the captured constructor is the built-in Error.
		panic(err)
	}
	return e
}

// newState builds context.state, JFrog's StateManager [D]: get, set, has,
// delete, clear and getAll over the state the Run carried. set holds the
// state to model.ValidateWorkerState's limits (10 items, 40-character keys,
// 250-character values) and throws, leaving it unchanged, when it would
// break them. The final map is the Result's StagedState.
func (x *execution) newState() *goja.Object {
	key := func(call goja.FunctionCall) string { return call.Argument(0).String() }
	return x.object(map[string]any{
		"get": func(call goja.FunctionCall) goja.Value {
			if v, ok := x.staged[key(call)]; ok {
				return x.vm.ToValue(v)
			}
			return goja.Undefined()
		},
		"set": func(call goja.FunctionCall) goja.Value {
			// A value that is not a string is stored as its JSON [D].
			v := call.Argument(1)
			s := v.String()
			if _, isString := v.Export().(string); !isString {
				j, err := x.stringify(goja.Undefined(), v)
				if err != nil {
					x.throw(err)
				}
				if !goja.IsUndefined(j) {
					s = j.String()
				}
			}
			next := maps.Clone(x.staged)
			next[key(call)] = s
			if err := model.ValidateWorkerState(next); err != nil {
				x.throw(fmt.Errorf("%w: %s", errState, strings.TrimPrefix(err.Error(), model.ErrInvalidWorker.Error()+": ")))
			}
			x.staged = next
			return goja.Undefined()
		},
		"has": func(call goja.FunctionCall) goja.Value {
			_, ok := x.staged[key(call)]
			return x.vm.ToValue(ok)
		},
		"delete": func(call goja.FunctionCall) goja.Value {
			delete(x.staged, key(call))
			return goja.Undefined()
		},
		"clear": func(goja.FunctionCall) goja.Value {
			clear(x.staged)
			return goja.Undefined()
		},
		"getAll": func(goja.FunctionCall) goja.Value {
			// Sorted, so the copy's key order does not change from one
			// execution to the next.
			all := x.vm.NewObject()
			for _, k := range slices.Sorted(maps.Keys(x.staged)) {
				_ = all.Set(k, x.staged[k])
			}
			return all
		},
	})
}

// newCrypto builds context.crypto, JFrog's PlatformCrypto [D]: hash and
// hmac with sha256 or sha512, and randomBytes of 1 to 4,096 bytes, each
// encoded as hex unless base64 is asked for. The errors are JFrog's texts.
func (x *execution) newCrypto() *goja.Object {
	return x.object(map[string]any{
		"hash": func(call goja.FunctionCall) goja.Value {
			h := x.hasher("hash", call.Argument(0))
			enc := x.encoding(call.Argument(2))
			hh := h()
			hh.Write([]byte(call.Argument(1).String()))
			return x.vm.ToValue(encode(enc, hh.Sum(nil)))
		},
		"hmac": func(call goja.FunctionCall) goja.Value {
			h := x.hasher("hmac", call.Argument(0))
			enc := x.encoding(call.Argument(3))
			m := hmac.New(h, []byte(call.Argument(1).String()))
			m.Write([]byte(call.Argument(2).String()))
			return x.vm.ToValue(encode(enc, m.Sum(nil)))
		},
		"randomBytes": func(call goja.FunctionCall) goja.Value {
			f := call.Argument(0).ToFloat()
			if f < 1 || f != math.Trunc(f) || math.IsInf(f, 0) {
				x.throw(errRandomSize)
			}
			if f > maxRandomBytes {
				x.throw(errRandomTooLarge)
			}
			enc := x.encoding(call.Argument(1))
			b := make([]byte, int(f))
			_, _ = rand.Read(b) // crypto/rand.Read never fails
			return x.vm.ToValue(encode(enc, b))
		},
	})
}

// hasher returns the hash an algorithm argument names, or throws JFrog's
// text for what names none.
func (x *execution) hasher(what string, alg goja.Value) func() hash.Hash {
	switch alg.String() {
	case "sha256":
		return sha256.New
	case "sha512":
		return sha512.New
	}
	x.throw(fmt.Errorf("Unsupported %s algorithm '%s'. Supported: sha256, sha512", what, alg.String())) //nolint:err113,staticcheck // JFrog's text
	return nil
}

// encoding returns an encoding argument, hex when it is absent, or throws
// JFrog's text for one it does not support.
func (x *execution) encoding(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) {
		return "hex"
	}
	if s := v.String(); s == "hex" || s == "base64" {
		return s
	}
	x.throw(fmt.Errorf("Unsupported encoding '%s'. Supported: hex, base64", v.String())) //nolint:err113,staticcheck // JFrog's text
	return ""
}

func encode(enc string, b []byte) string {
	if enc == "base64" {
		return base64.StdEncoding.EncodeToString(b)
	}
	return hex.EncodeToString(b)
}

// secret is context.secrets.get(key) [J]: a blocking call the server
// answers with the saved value, a test's staged one, or nothing, which the
// script reads as undefined [I]. Only the value asked for crosses the pipe.
func (x *execution) secret(call goja.FunctionCall) goja.Value {
	return x.callSync(runctx.ServiceSecrets, "get", []goja.Value{call.Argument(0)})
}

// property is context.properties.get(key) [J]: the worker's property from
// the Run, or undefined for an unknown key [I].
func (x *execution) property(call goja.FunctionCall) goja.Value {
	if v, ok := x.run.Context.Properties[call.Argument(0).String()]; ok {
		return x.vm.ToValue(v)
	}
	return goja.Undefined()
}
