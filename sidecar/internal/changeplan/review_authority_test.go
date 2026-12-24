package changeplan

import (
	"context"
	"errors"
	"testing"
	"time"
)

// No concurrent access tests here. Receipt encoding is stateless. The
// command integration tests exercise account changes between transitions.
func TestReviewCredentialCannotBeInferredFromChannel(t *testing.T) {
	ctx := t.Context()
	session := WithReviewUser(ctx, 7, time.UnixMicro(1712345678123456))
	p := Plan{OriginRef: reviewPrefix + "1"}
	tests := []struct {
		name string
		ctx  context.Context
		via  Via
		want string
	}{
		{"local", session, ViaAPI, "user"},
		{"chat", session, ViaChat, "user"},
		{"missing control", ctx, ViaAPI, ""},
		{"no creation time", WithReviewUser(ctx, 7, time.Time{}), ViaUI, ""},
		{"wrong session", WithReviewUser(ctx, 8, time.Now()), ViaAPI, ""},
		{"no credential for CLI", ctx, ViaCLI, ""},
		{"operator", WithReviewToken(ctx, "public-id", 7), ViaAPI, "operator_token"},
		{"missing token", WithReviewToken(ctx, "", 7), ViaAPI, ""},
		{"missing owner", WithReviewToken(ctx, "public-id", 0), ViaAPI, ""},
		{"wrong owner", WithReviewToken(ctx, "public-id", 9), ViaCLI, ""},
		{"session only", WithReviewToken(ctx, "public-id", 7), ViaUI, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			details := map[string]any{}
			err := recordReviewAuthority(tc.ctx, nil, p, 7, tc.via, details)
			proof, ok := details["review_authority"].(reviewCredential)
			if tc.want == "" {
				if !errors.Is(err, ErrNotApprovable) || ok {
					t.Fatalf("accepted invalid proof: %+v %v", proof, err)
				}
			} else if err != nil || !ok || proof.Owner != 7 || proof.Kind != tc.want {
				t.Fatalf("lost approval provenance: %+v %v", proof, err)
			}
			if tc.want == "user" && proof.CreatedUS != 1712345678123456 {
				t.Fatalf("lost account microseconds: %+v", proof)
			}
		})
	}
}

func TestReviewAuthorityFailsClosedWithoutStorage(t *testing.T) {
	a := ReviewAuthority{}
	c := reviewCredential{Kind: "user", Owner: 7}
	if err := a.check(t.Context(), a.Control, c, "orders"); !errors.Is(err, errReviewAuthority) {
		t.Fatalf("authority from empty configuration: %v", err)
	}
	detail := map[string]any{"original": true}
	err := recordReviewAuthority(t.Context(), nil, Plan{OriginRef: "operator"}, 7, ViaCLI, detail)
	if err != nil || len(detail) != 1 || detail["original"] != true {
		t.Fatalf("unrelated plan altered: %v %v", detail, err)
	}
}
