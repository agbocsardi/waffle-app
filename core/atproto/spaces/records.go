package spaces

import (
	"encoding/json"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
)

// Account is an authenticated AT Protocol account. PDS is the HTTPS origin
// that issued AccessJWT; bearer requests always go there directly.
//
// DPoP selects the account's authentication scheme: nil means the access token
// is a Bearer token (dev password login), non-nil means the token is DPoP-bound
// (OAuth) and every account request must carry a proof.
type Account struct {
	DID       string
	PDS       string // HTTPS login origin
	AccessJWT string
	DPoP      *dpop.Prover // nil => Bearer auth (dev password); non-nil => DPoP auth (OAuth)
}

// BlobRef is a reference to an uploaded blob.
type BlobRef struct {
	Type string `json:"$type"`
	Ref  struct {
		Link string `json:"$link"`
	} `json:"ref"`
	MimeType string `json:"mimeType"`
	Size     int64  `json:"size"`
}

// RecordRef identifies a record by AT URI and CID.
type RecordRef struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

// Record is one record of a space listing.
type Record struct {
	Collection string          `json:"collection"`
	RKey       string          `json:"rkey"`
	CID        string          `json:"cid"`
	Value      json.RawMessage `json:"value"`
}

// Member is a space member's access level.
type Member struct {
	DID   string `json:"did"`
	Read  bool   `json:"read"`
	Write bool   `json:"write"`
}
