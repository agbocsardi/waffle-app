# Test Video Fixtures

Short MP4 videos for local UI testing.

## Generate

```bash
./fixtures/generate.sh
```

This creates `fixtures/out/alice.mp4`, `bob.mp4`, and `carol.mp4`.

## Use

Upload them via the web UI or curl while the server is running:

```bash
conv_id="your-conversation-id"
curl -b cookie.txt -F "file=@fixtures/out/alice.mp4" -F "conversation_id=${conv_id}" http://127.0.0.1:8080/api/upload
```

Generated `.mp4` files are ignored by git; only the generation script and this README are tracked.
