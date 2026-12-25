package llm

import (
	"encoding/json"
	"fmt"
)

// Gemini returns an opaque thought_signature on some function calls.
// Keep only that field in the running conversation. It is never argument
// data, an instruction, an authorization token or a stored review field.
type toolSignature struct {
	client                *Client
	generation            uint64
	id, name, args, value string
}

type signatureFields struct {
	Google struct {
		Signature string `json:"thought_signature"`
	} `json:"google"`
}

const maxSignatureBytes = 64 << 10

// Parse the optional extension after charging the response. A malformed
// signature must not turn a billed turn into a free retry.
func (c *Client) bindSignatures(calls []ToolCall, raw []wireToolCall, gen uint64) error {
	for i, w := range raw {
		if len(w.Extra) == 0 {
			continue
		}
		var extra signatureFields
		if json.Unmarshal(w.Extra, &extra) != nil ||
			len(extra.Google.Signature) > maxSignatureBytes {
			return fmt.Errorf("%w: invalid provider signature", ErrMalformedToolCall)
		}
		if extra.Google.Signature != "" {
			tc := &calls[i]
			tc.signature = &toolSignature{client: c, generation: gen, id: tc.ID,
				name: tc.Name, args: string(tc.Arguments), value: extra.Google.Signature}
		}
	}
	return nil
}

// Never move a signature to a different call or send it to a replacement
// provider. Restore it before wire size, request budget and throttle checks.
func (c *Client) replaySignatures(req *toolChatRequest, msgs []Message, gen uint64) error {
	for i, msg := range msgs {
		for j, tc := range msg.ToolCalls {
			s := tc.signature
			if s == nil {
				continue
			}
			if msg.Role != "assistant" || s.client != c || gen != s.generation ||
				s.id != tc.ID || s.name != tc.Name || s.args != string(tc.Arguments) {
				return fmt.Errorf("%w: changed provider or signed call", ErrInvalidToolRequest)
			}
			var extra signatureFields
			extra.Google.Signature = s.value
			doc, err := json.Marshal(extra)
			if err != nil {
				return fmt.Errorf("encode provider signature: %w", err)
			}
			req.Messages[i].ToolCalls[j].Extra = doc
		}
	}
	return nil
}
