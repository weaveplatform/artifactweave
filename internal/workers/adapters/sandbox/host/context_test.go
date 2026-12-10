package host

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dop251/goja"

	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	"github.com/weaveplatform/artifactweave/internal/workers/core/runctx"
)

func TestUnitHostContextCallAtBreach(t *testing.T) {
	t.Parallel()
	var pipe bytes.Buffer
	x := newExecution(newHelper(&pipe, options{}), &sandbox.Run{ExecutionID: "current"})
	if err := x.newRuntime(); err != nil {
		t.Fatal(err)
	}
	// Place a limit interruption exactly between preparing the arguments
	// and writing the Call, as a timer interrupting a native call can do.
	stringify := x.stringify
	x.stringify = func(this goja.Value, args ...goja.Value) (goja.Value, error) {
		v, err := stringify(this, args...)
		x.breach(sandbox.BreachTime)
		return v, err
	}
	if _, err := x.sendCall("echo", "echo", nil); !errors.Is(err, errStopped) {
		t.Fatalf("sendCall at breach = %v, want execution stopped", err)
	}
	m, err := sandbox.ReadFrame(&pipe)
	if b, ok := m.(*sandbox.Breach); err != nil || !ok || b.Kind != sandbox.BreachTime || pipe.Len() != 0 {
		t.Fatalf("frames = %+v, %v with %d bytes left, want only the time breach", m, err, pipe.Len())
	}
}

// fakeServices answers the context members' Calls as the server would,
// recording each call.
type fakeServices struct {
	mu    sync.Mutex
	calls []sandbox.Call
	// answer returns a call's value or error.
	answer func(sandbox.Call) (string, string)
}

func (f *fakeServices) serve(c *conn) {
	fn := func(call *sandbox.Call) *sandbox.Reply {
		f.mu.Lock()
		f.calls = append(f.calls, *call)
		f.mu.Unlock()
		value, errText := f.answer(*call)
		r := &sandbox.Reply{ExecutionID: call.ExecutionID, CallID: call.CallID, Error: errText}
		if value != "" {
			r.Value = json.RawMessage(value)
		}
		return r
	}
	c.services.Store(&fn)
}

func (f *fakeServices) recorded() []sandbox.Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sandbox.Call(nil), f.calls...)
}

func TestUnitContextState(t *testing.T) {
	c, _ := startInProcess(t)
	c.runContext = &sandbox.RunContext{State: map[string]string{"kept": "1", "gone": "2"}}
	out := c.execute(compile(t, `export default async (context) => {
		const s = context.state;
		const seen = [s.get("kept"), s.has("gone"), s.get("none"), JSON.stringify(s.getAll())];
		s.delete("gone");
		s.delete("never");
		s.set("n", 42);
		s.set("o", {a: [1]});
		s.set("str", "plain");
		return seen.concat([s.get("n"), s.get("o"), s.has("gone")]);
	}`), "", relaxed(), false)
	succeeded(t, out, `["1",true,null,"{\"gone\":\"2\",\"kept\":\"1\"}","42","{\"a\":[1]}",false]`)
	if want := map[string]string{"kept": "1", "n": "42", "o": `{"a":[1]}`, "str": "plain"}; !maps.Equal(out.res.StagedState, want) {
		t.Fatalf("StagedState = %v, want %v", out.res.StagedState, want)
	}

	// The limits throw and leave the state as it was: an eleventh key, a
	// 41-character key and a 251-character value.
	c.runContext = &sandbox.RunContext{}
	for _, tc := range []struct{ name, set, want string }{
		{"eleventh key", `for (let i = 0; i < 11; i++) context.state.set("k" + i, "v")`, "11 state items exceeds 10"},
		{"long key", `context.state.set("` + strings.Repeat("k", 41) + `", "v")`, "state key"},
		{"long value", `context.state.set("k", "` + strings.Repeat("v", 251) + `")`, "state value of \"k\" is too long"},
	} {
		out := c.execute(compile(t, `export default async (context) => {
			context.state.set("first", "1");
			try { `+tc.set+` } catch (e) { return [e.message, Object.keys(context.state.getAll()).length] }
			return "no error";
		}`), "", relaxed(), false)
		var got []any
		if err := json.Unmarshal(out.res.Value, &got); err != nil || len(got) != 2 ||
			!strings.Contains(got[0].(string), tc.want) || !strings.HasPrefix(got[0].(string), "context.state: ") {
			t.Fatalf("%s: %s %q %s", tc.name, out.res.ErrorCode, out.res.ErrorMessage, out.res.Value)
		}
		if tc.name == "eleventh key" && got[1].(float64) != 10 || tc.name != "eleventh key" && got[1].(float64) != 1 {
			t.Fatalf("%s: the state holds %v keys after the refusal", tc.name, got[1])
		}
	}
	// Exactly at the limits is accepted; clear empties the state.
	out = c.execute(compile(t, `export default async (context) => {
		for (let i = 0; i < 9; i++) context.state.set("k" + i, "v");
		context.state.set("`+strings.Repeat("k", 40)+`", "`+strings.Repeat("v", 250)+`");
		const n = Object.keys(context.state.getAll()).length;
		context.state.clear();
		return [n, Object.keys(context.state.getAll()).length];
	}`), "", relaxed(), false)
	succeeded(t, out, `[10,0]`)
	if len(out.res.StagedState) != 0 {
		t.Fatalf("StagedState after clear = %v", out.res.StagedState)
	}
}

func TestUnitContextCrypto(t *testing.T) {
	c, _ := startInProcess(t)
	h256, h512 := sha256.Sum256([]byte("hello")), sha512.Sum512([]byte("hello"))
	m256 := hmac.New(sha256.New, []byte("secret"))
	m256.Write([]byte("hello"))
	m512 := hmac.New(sha512.New, []byte("secret"))
	m512.Write([]byte("hello"))
	want, _ := json.Marshal([]string{
		hex.EncodeToString(h256[:]),
		hex.EncodeToString(h512[:]),
		base64.StdEncoding.EncodeToString(h512[:]),
		hex.EncodeToString(m256.Sum(nil)),
		base64.StdEncoding.EncodeToString(m512.Sum(nil)),
	})
	succeeded(t, c.execute(compile(t, `export default async (context) => [
		context.crypto.hash("sha256", "hello"),
		context.crypto.hash("sha512", "hello", "hex"),
		context.crypto.hash("sha512", "hello", "base64"),
		context.crypto.hmac("sha256", "secret", "hello"),
		context.crypto.hmac("sha512", "secret", "hello", "base64"),
	]`), "", relaxed(), false), string(want))

	out := c.execute(compile(t, `export default async (context) => {
		const a = context.crypto.randomBytes(32), b = context.crypto.randomBytes(32);
		return [a.length, /^[0-9a-f]+$/.test(a), a !== b, context.crypto.randomBytes(4096, "base64").length];
	}`), "", relaxed(), false)
	succeeded(t, out, `[64,true,true,5464]`)

	for src, msg := range map[string]string{
		`context.crypto.randomBytes(4097)`:             "crypto.randomBytes size cannot exceed 4096 bytes",
		`context.crypto.randomBytes(0)`:                "crypto.randomBytes size must be a positive integer",
		`context.crypto.randomBytes(1.5)`:              "crypto.randomBytes size must be a positive integer",
		`context.crypto.randomBytes("x")`:              "crypto.randomBytes size must be a positive integer",
		`context.crypto.hash("md5", "x")`:              "Unsupported hash algorithm 'md5'. Supported: sha256, sha512",
		`context.crypto.hmac("sha1", "k", "x")`:        "Unsupported hmac algorithm 'sha1'. Supported: sha256, sha512",
		`context.crypto.hash("sha256", "x", "latin1")`: "Unsupported encoding 'latin1'. Supported: hex, base64",
	} {
		failed(t, c.execute(compile(t, `export default (context) => `+src), "", relaxed(), false), sandbox.CodeScriptError, msg)
	}
}

func TestUnitContextRemainingTime(t *testing.T) {
	c, _ := startInProcess(t)
	lim := relaxed()
	lim.Deadline = time.Now().Add(time.Minute)
	out := c.execute(compile(t, `export default async (context) => {
		const before = context.getRemainingExecutionTime();
		await context.wait(50);
		const after = context.getRemainingExecutionTime();
		return [Number.isInteger(before), before > 0 && before <= 60000, after < before];
	}`), "", lim, false)
	succeeded(t, out, `[true,true,true]`)
}

// TestUnitContextMembers covers the members the server answers: each sends
// the Call runctx serves, with JFrog's argument order, and turns the reply
// into the script's value or error.
func TestUnitContextMembers(t *testing.T) {
	if runctx.MaxResponse != sandbox.MaxFrame {
		t.Fatalf("runctx.MaxResponse %d is not the frame cap %d", runctx.MaxResponse, sandbox.MaxFrame)
	}
	c, _ := startInProcess(t)
	c.runContext = &sandbox.RunContext{BaseURL: "https://reg.example", Properties: map[string]string{"p": "v"}}
	f := &fakeServices{answer: func(call sandbox.Call) (string, string) {
		var args []json.RawMessage
		_ = json.Unmarshal(call.Args, &args)
		switch call.Service + "." + call.Method {
		case "token.get":
			return `"tok"`, ""
		case "secrets.get":
			if string(args[0]) == `"k"` {
				return `"s3cr3t"`, ""
			}
			return "", ""
		case "platform.request":
			var endpoint string
			_ = json.Unmarshal(args[1], &endpoint)
			if endpoint == "/denied" {
				return `{"status":403,"statusText":"Forbidden","headers":{},"data":{"errors":[]}}`, ""
			}
			if endpoint == "/fail" {
				return "", "the platform client is not ready"
			}
			return `{"status":200,"statusText":"OK","headers":{"a":"b"},"data":` + string(call.Args) + `}`, ""
		case "axios.request":
			var cfg struct {
				URL string `json:"url"`
			}
			_ = json.Unmarshal(args[0], &cfg)
			if strings.HasSuffix(cfg.URL, "/missing") {
				return `{"status":404,"statusText":"Not Found","headers":{},"data":"nope"}`, ""
			}
			return `{"status":200,"statusText":"OK","headers":{},"data":` + string(args[0]) + `}`, ""
		case "axios.forget":
			return "null", ""
		}
		return "", "unknown context call"
	}}
	f.serve(c)
	out := c.execute(compile(t, `export default async (context) => {
		const t1 = context.platformToken, t2 = context.platformToken;
		const get = await context.clients.platformHttp.get("/g", {h: "1"});
		const post = await context.clients.platformHttp.post("/p", {d: 1}, {h: "2"});
		const del = await context.clients.platformHttp.delete("/d");
		const req = await context.clients.platformHttp.request("PUT", "/r", {h: "3"}, "body");
		let denied;
		try { await context.clients.platformHttp.get("/denied") } catch (e) { denied = [e.message, e.status] }
		let failed;
		try { await context.clients.platformHttp.get("/fail") } catch (e) { failed = e.message }
		const ax = await context.clients.axios.post("https://x.example/a", {d: 2}, {headers: {h: "4"}, params: {q: 1}});
		let missing;
		try { await context.clients.axios.get("https://x.example/missing") } catch (e) {
			missing = [e.message, e.response.status, e.response.data, e.name, e.code];
		}
		const lenient = await context.clients.axios.request({url: "https://x.example/missing", validateStatus: () => true});
		const forgot = context.clients.axios.postAndForget("https://x.example/f", {d: 3});
		context.clients.axios.getAndForget("https://x.example/g");
		return {
			tokens: [t1, t2], baseUrl: context.baseUrl,
			get: [get.status, get.headers, get.data, "statusText" in get], post: post.data, del: del.data, req: req.data,
			denied, failed, ax: [ax.status, ax.statusText, ax.data], missing, lenient: lenient.status,
			forgot: await forgot,
			secrets: [context.secrets.get("k"), context.secrets.get("other")],
			props: [context.properties.get("p"), context.properties.get("q")],
		};
	}`), "", relaxed(), false)
	if out.res.ErrorCode != "" {
		t.Fatalf("members: %s %q", out.res.ErrorCode, out.res.ErrorMessage)
	}
	var got map[string]any
	if err := json.Unmarshal(out.res.Value, &got); err != nil {
		t.Fatal(err)
	}
	wantJSON := `{
		"tokens":["tok","tok"],"baseUrl":"https://reg.example",
		"get":[200,{"a":"b"},["GET","/g",{"h":"1"},null],false],
		"post":["POST","/p",{"h":"2"},{"d":1}],
		"del":["DELETE","/d",null,null],
		"req":["PUT","/r",{"h":"3"},"body"],
		"denied":["Request failed with status code 403",403],
		"failed":"the platform client is not ready",
		"ax":[200,"OK",{"method":"post","url":"https://x.example/a","headers":{"h":"4"},"params":{"q":1},"data":{"d":2}}],
		"missing":["Request failed with status code 404",404,"nope","AxiosError","ERR_BAD_REQUEST"],
		"lenient":404,
		"secrets":["s3cr3t",null],
		"props":["v",null]
	}`
	var want map[string]any
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		g, _ := json.Marshal(got[k])
		w, _ := json.Marshal(v)
		if string(g) != string(w) {
			t.Errorf("%s = %s, want %s", k, g, w)
		}
	}
	if _, ok := got["forgot"]; ok {
		t.Errorf("an *AndForget call resolved with %v, want undefined", got["forgot"])
	}
	// The getter issued one token for two reads.
	tokens := 0
	for _, call := range f.recorded() {
		if call.Service == runctx.ServiceToken {
			tokens++
		}
	}
	if tokens != 1 {
		t.Fatalf("%d token calls for two reads, want 1", tokens)
	}

	// A script that never reads the token asks for none, and an unawaited
	// *AndForget is no floating promise.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	succeeded(t, c.execute(compile(t, `export default async (context) => {
		context.clients.axios.deleteAndForget("https://x.example/d");
		return context.secrets.get("k");
	}`), "", relaxed(), false), `"s3cr3t"`)
	for _, call := range f.recorded() {
		if call.Service == runctx.ServiceToken {
			t.Fatal("a script that never read platformToken asked for one")
		}
	}
	// A token the server refuses throws from the getter.
	f.answer = func(sandbox.Call) (string, string) { return "", runctx.MsgTokenUnavailable }
	failed(t, c.execute(compile(t, `export default (context) => context.platformToken`), "", relaxed(), false),
		sandbox.CodeScriptError, runctx.MsgTokenUnavailable)
}
