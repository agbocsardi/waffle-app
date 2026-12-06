package spaces

import "encoding/json"

// Account is an authenticated AT Protocol account. PDS is the HTTPS origin
// that issued AccessJWT; bearer requests always go there directly.
type Account struct {
	DID       string
	PDS       string // HTTPS login origin
	AccessJWT string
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
