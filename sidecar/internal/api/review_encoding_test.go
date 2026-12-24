package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/approvalcard"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// The compatibility checks are local and stateless. PostgreSQL, concurrent
// tabs and changed registrations are covered in the scoped route tests.
func TestApprovalRejectReviewEncoding(t *testing.T) {
	b := cardRegistration{key: "catalog"}
	c := approvalcard.Card{Database: "orders", QueueID: 7, ProposedAt: time.UnixMicro(1234567)}
	c.Reference.Digest, c.CardHash, c.Risk.Tier = "revision", "card", "low"
	fields := []string{"approval-review-v1", "catalog", "orders", "7", "1234567",
		"revision", "card", "low"}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	if b.reviewHash(c) != hex.EncodeToString(sum[:]) {
		t.Fatal("approval card no longer matches the existing review format")
	}
}

func TestInboxSeenReviewEncoding(t *testing.T) {
	i := visitIdentity{Database: "orders", ID: 31}
	inst := &fleet.DatabaseInstance{RegisteredAt: time.Unix(0, 123456789)}
	key, tag, err := i.keys(inst, "12", 7, time.UnixMicro(345))
	wire, marshalErr := json.Marshal(i)
	want := sha256.Sum256(wire)
	if err != nil || marshalErr != nil || !hmac.Equal(key, want[:]) {
		t.Fatalf("inbox identity changed: %v, %v", err, marshalErr)
	}
	text := hex.EncodeToString(want[:]) + ".7.345.12.123456789." + fmt.Sprintf("%p", inst)
	mac := hmac.New(sha256.New, visitProcessKey)
	if _, err := mac.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if tag != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("visit tag no longer matches the existing browser format")
	}
	i.CreatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	key, tag, err = i.keys(inst, "12", 7, time.UnixMicro(345))
	if err == nil || key != nil || tag != "" {
		t.Fatal("unencodable registration must not produce a key or tag")
	}
}
