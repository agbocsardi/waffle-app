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
	Offline                                                  bool
	Op, Origin, Input, Callback, DID, TargetDID, Space, RKey, Query, Cursor string
	Pending                                                                 browser.Pending
	Record                                                                  waffle.VideoRecord
	Metadata                                                                media.Metadata
	Bookmark                                                                waffle.BookmarkRecord
	ReadState                                                               waffle.ReadStateRecord
	KeyBackup                                                               waffle.KeyBackupRecord
	Settings                                                                waffle.SettingsRecord
	MemberKey                                                               waffle.MemberKeyRecord
	Declaration                                                             waffle.DeclarationRecord
	Key                                                                     []byte
	Index, Limit                                                            int
	PositionMs                                                              int64
	Durations                                                               []int64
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
	case "sealMetadata":
		if sealer != nil {
			return sealer.AddMetadata(q.Metadata)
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
	case "openMetadata":
		return q.Record.OpenMetadata(q.Key, data)
	case "formatReply":
		return q.Metadata.FormatReplySnippet(q.PositionMs), nil
	case "searchHandles":
		return browser.SearchHandles(ctx, q.Query, q.Limit)
	case "getProfile":
		return browser.FetchProfile(ctx, q.Input)
	case "getFollows":
		return browser.FetchFollows(ctx, q.Input, q.Cursor, q.Limit)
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
		if client != nil {
			_ = client.Logout(ctx)
			client = nil
		}
		return nil, nil
	case "space", "personalSpace", "upload", "uploadMetadata", "uploadEnvelope",
		"publish", "read", "download", "downloadMetadata",
		"putBookmark", "putReadState", "putKeyBackup", "putSettings", "putMemberKey",
		"putDeclaration", "deleteDeclaration", "getDeclaration":
		if client == nil {
			return nil, errors.New("sign in again")
		}
		if err = client.Authorize(ctx, q.DID); err != nil {
			return nil, err
		}
		switch q.Op {
		case "space":
			return client.CreateSpace(ctx)
		case "personalSpace":
			return client.CreatePersonalSpace(ctx)
		case "upload":
			return nil, client.Upload(ctx, q.Record, q.Index, data)
		case "uploadMetadata":
			return nil, client.UploadMetadata(ctx, q.Record, data)
		case "uploadEnvelope":
			return nil, client.UploadKeyEnvelope(ctx, q.Record, data)
		case "publish":
			return nil, client.Publish(ctx, q.Space, q.RKey, q.Record)
		case "read":
			return nil, client.Read(ctx, q.Space, q.RKey, q.Record)
		case "download":
			return client.Download(ctx, q.Record, q.Key, q.Index, q.Offline)
		case "downloadMetadata":
			return client.DownloadMetadata(ctx, q.Record, q.Key, q.Offline)
		case "putBookmark":
			return nil, client.PutBookmark(ctx, q.Space, q.RKey, q.Bookmark)
		case "putReadState":
			return nil, client.PutReadState(ctx, q.Space, q.RKey, q.ReadState)
		case "putKeyBackup":
			return nil, client.PutKeyBackup(ctx, q.Space, q.KeyBackup)
		case "putSettings":
			return nil, client.PutSettings(ctx, q.Space, q.Settings)
		case "putMemberKey":
			return nil, client.PutMemberKey(ctx, q.Space, q.MemberKey)
		case "putDeclaration":
			return nil, client.PutDeclaration(ctx, q.Declaration)
		case "deleteDeclaration":
			return nil, client.DeleteDeclaration(ctx)
		case "getDeclaration":
			return client.GetDeclaration(ctx, q.TargetDID)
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
