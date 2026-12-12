//go:build js && wasm

// The worker dispatches one call at a time. JSON carries control fields only.
// Media crosses as transferable Uint8Arrays, never base64 or a whole movie.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"syscall/js"
	"time"

	"github.com/agbocsardi/waffle-app/core/browser"
	"github.com/agbocsardi/waffle-app/core/media"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

type request struct {
	Op, Origin, Input, Callback, DID, Space, RKey string
	Pending                                       browser.Pending
	Record                                        waffle.VideoRecord
	Key                                           []byte
	Index                                         int
	Durations                                     []int64
}

var (
	client *browser.Client
	sealer *waffle.Sealer
)

func run(q request, data []byte) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var err error
	switch q.Op {
	case "begin":
		sealer, err = waffle.NewSealer(q.Durations)
		return nil, err
	case "seal":
		if sealer != nil {
			return sealer.Add(q.Index, data)
		}
	case "finish":
		if sealer != nil {
			r, k, err := sealer.Finish()
			sealer = nil
			return map[string]any{"record": r, "key": k, "rkey": browser.NewRecordKey()}, err
		}
	case "timeline":
		if _, err = q.Record.PartRef(-1); err != nil {
			return nil, err
		}
		ds := make([]int64, len(q.Record.Media.Segments))
		for i, s := range q.Record.Media.Segments {
			ds[i] = s.DurationMs
		}
		starts, duration := media.SegmentStarts(ds)
		return map[string]any{"starts": starts, "duration": duration}, nil
	case "demo":
		return q.Record.OpenPart(media.DemoKey(), q.Index, data)
	case "open":
		return q.Record.OpenPart(q.Key, q.Index, data)
	case "login", "complete":
		client, err = browser.New(q.Origin)
		if err != nil {
			return nil, err
		}
		if q.Op == "login" {
			return client.Start(ctx, q.Input)
		}
		return client.Complete(ctx, q.Pending, q.Callback)
	case "logout":
		client = nil
		return nil, nil
	case "space", "upload", "publish", "read", "download":
		if client == nil {
			return nil, errors.New("sign in again")
		}
		if err = client.Authorize(ctx, q.DID); err != nil {
			return nil, err
		}
		switch q.Op {
		case "space":
			return client.CreateSpace(ctx)
		case "upload":
			return nil, client.Upload(ctx, q.Record, q.Index, data)
		case "publish":
			return nil, client.Publish(ctx, q.Space, q.RKey, q.Record)
		case "read":
			return nil, client.Read(ctx, q.Space, q.RKey, q.Record)
		case "download":
			sealed, err := client.Download(ctx, q.Record, q.Index)
			if err != nil {
				return nil, err
			}
			return q.Record.OpenPart(q.Key, q.Index, sealed)
		}
	}
	return nil, errors.New("unexpected worker command")
}

func main() {
	js.Global().Set("waffle", js.FuncOf(func(_ js.Value, args []js.Value) any {
		// Fetch returns a promise. Yield to JavaScript before waiting for it.
		go func() {
			done := args[2]
			var q request
			if err := json.Unmarshal([]byte(args[0].String()), &q); err != nil {
				done.Invoke("invalid request")
				return
			}
			n := args[1].Length()
			if n > 5000000 {
				done.Invoke("oversized part")
				return
			}
			data := make([]byte, n)
			js.CopyBytesToGo(data, args[1])
			result, err := run(q, data)
			if err != nil {
				done.Invoke(err.Error())
				return
			}
			if b, ok := result.([]byte); ok {
				out := js.Global().Get("Uint8Array").New(len(b))
				js.CopyBytesToJS(out, b)
				done.Invoke(nil, out)
				return
			}
			raw, err := json.Marshal(result)
			if err != nil {
				done.Invoke("invalid response")
				return
			}
			done.Invoke(nil, string(raw))
		}()
		return nil
	}))
	select {}
}
