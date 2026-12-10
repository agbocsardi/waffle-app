//go:build snowglobe

package spaces

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// BlobRangeProbe is what one ranged space blob read returned.
type BlobRangeProbe struct {
	// Status is the HTTP status: 206 when the range was honoured, 200 when the
	// whole blob came back.
	Status int
	// Length is how many bytes the response body held.
	Length int64
	// ContentRange and AcceptRanges are the response headers, empty when the
	// PDS did not send them.
	ContentRange string
	AcceptRanges string
}

// ProbeBlobRange reads bytes start-end of a space blob with a Range header,
// which GetBlob never sends. It is test-only (this file builds only under the
// snowglobe tag) and exists so a live test can ask whether the PDS honours
// ranges without widening the production client.
func (c *Client) ProbeBlobRange(ctx context.Context, cred Credential, repoDID, cid string, start, end int64) (BlobRangeProbe, error) {
	if cid == "" {
		return BlobRangeProbe{}, errors.New("spaces: blob CID is required")
	}
	req, err := c.spaceRequest(ctx, cred, http.MethodGet, nsidGetBlob, repoDID, url.Values{"cid": {cid}})
	if err != nil {
		return BlobRangeProbe{}, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := c.httpClient().Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return BlobRangeProbe{}, ctxErr
		}
		return BlobRangeProbe{}, fmt.Errorf("spaces: probe blob range: %w", err)
	}
	defer resp.Body.Close()

	probe := BlobRangeProbe{
		Status:       resp.StatusCode,
		ContentRange: resp.Header.Get("Content-Range"),
		AcceptRanges: resp.Header.Get("Accept-Ranges"),
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return probe, readXRPCError(resp)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil {
		return probe, fmt.Errorf("spaces: probe blob range body: %w", err)
	}
	probe.Length = n
	return probe, nil
}
