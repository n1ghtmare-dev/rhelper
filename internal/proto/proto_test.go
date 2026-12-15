package proto

import (
	"encoding/json"
	"reflect"
	"testing"
)

func raw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequestRoundTrip(t *testing.T) {
	in := Request{ID: "1", Op: OpExec, Args: raw(t, ExecArgs{Shell: "cmd", Command: "ver"})}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip mismatch:\n in=%+v\nout=%+v", in, out)
	}
	var args ExecArgs
	if err := json.Unmarshal(out.Args, &args); err != nil {
		t.Fatal(err)
	}
	if args.Shell != "cmd" || args.Command != "ver" {
		t.Fatalf("args = %+v", args)
	}
}

func TestExecArgsDefaults(t *testing.T) {
	if got := (ExecArgs{}).Normalized().TimeoutSec; got != 120 {
		t.Fatalf("default TimeoutSec = %d, want 120", got)
	}
	if got := (ExecArgs{TimeoutSec: 99999}).Normalized().TimeoutSec; got != 3600 {
		t.Fatalf("max TimeoutSec = %d, want 3600", got)
	}
	if got := (ExecArgs{TimeoutSec: 30}).Normalized().TimeoutSec; got != 30 {
		t.Fatalf("TimeoutSec = %d, want 30", got)
	}
	if got := (ExecArgs{TimeoutSec: -5}).Normalized().TimeoutSec; got != 120 {
		t.Fatalf("negative TimeoutSec = %d, want 120", got)
	}
}

func TestWireTagsSnakeCase(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{Hello{DeviceID: "d", Desktop: true}, `{"device_id":"d","version":"","os":"","arch":"","hostname":"","desktop":true}`},
		{ExecResult{ExitCode: 1, TimedOut: true, DurationMs: 5}, `{"stdout":"","stderr":"","exit_code":1,"timed_out":true,"truncated":false,"duration_ms":5}`},
		{FileReadResult{DataB64: "QQ==", Offset: 2, Size: 3, EOF: true}, `{"data_b64":"QQ==","offset":2,"size":3,"eof":true}`},
		{FileReadArgs{Path: "p", Offset: 4}, `{"path":"p","offset":4}`},
		{FileWriteArgs{Path: "p", DataB64: "QQ==", Offset: 0, Truncate: true}, `{"path":"p","data_b64":"QQ==","mkdirs":false,"truncate":true}`},
		{FileWriteResult{Size: 1, Upload: ".rh-upload-1"}, `{"size":1,"upload":".rh-upload-1"}`},
		{ExecArgs{TimeoutSec: 5}, `{"shell":"","command":"","cwd":"","timeout_sec":5}`},
		{Screenshot{PNGB64: "x", OriginX: 1}, `{"png_b64":"x","width":0,"height":0,"scale":0,"origin_x":1,"origin_y":0}`},
		{Response{ID: "1", OK: true}, `{"id":"1","ok":true}`},
	}
	for _, c := range cases {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Errorf("%T:\n got %s\nwant %s", c.v, b, c.want)
		}
	}
}

func TestEventEncoding(t *testing.T) {
	tr, fa := true, false
	cases := []struct {
		ev   Event
		want string
	}{
		{Event{Event: EventPaused, Value: &tr}, `{"event":"paused","value":true}`},
		{Event{Event: EventPaused, Value: &fa}, `{"event":"paused","value":false}`}, // false kept via *bool
		{Event{Event: EventRenamed, Name: "Ноут"}, `{"event":"renamed","name":"Ноут"}`},
		{Event{Event: EventState, Online: true, Busy: true, Name: "pc"}, `{"event":"state","name":"pc","online":true,"busy":true}`},
		{Event{Event: EventExit}, `{"event":"exit"}`},
		{Event{Event: EventUninstall}, `{"event":"uninstall"}`},
	}
	for _, c := range cases {
		b, err := json.Marshal(c.ev)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Errorf("got %s, want %s", b, c.want)
		}
	}
}

func TestIsEvent(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{`{"event":"state","online":true}`, true},
		{`{"event":"paused","value":false}`, true},
		{`{"event":"uninstall"}`, true},
		{`{"event":""}`, false},
		{`{"id":"1","op":"ping","args":{}}`, false},
		{`{"id":"1","ok":true,"result":{"event":"x"}}`, false},
		{`{"device_id":"d","version":"dev"}`, false},
		{`not json`, false},
		{`[]`, false},
	}
	for _, c := range cases {
		if got := IsEvent([]byte(c.in)); got != c.want {
			t.Errorf("IsEvent(%s) = %v, want %v", c.in, got, c.want)
		}
	}
}
