package briefing

import "encoding/json"

// Render old generated prose from its stored counts. Keep the historical
// model flag, measured data and spend, and leave the stored row untouched.
func historicalView(r Record) Record {
	var data map[string]json.RawMessage
	var d Digest
	if r.LLMUsed {
		r.ContentText = "An earlier model wrote this note. Review the recorded evidence."
	}
	if json.Unmarshal(r.ContentJSON, &data) != nil || json.Unmarshal(data["digest"], &d) != nil {
		return r
	}
	if d.HeadlineSource != HeadlineModel && !r.LLMUsed {
		return r
	}
	d.HeadlineSource = HeadlineDeterministic
	d.HeadlineFallback = ""
	d.Headline = DeterministicHeadline(d.Counts)
	if d.Empty() {
		d.Headline = "No changes recorded in this period. Check Issues for current work."
	}
	r.ContentText = d.Text()
	b, err := json.Marshal(d)
	if err != nil {
		return r
	}
	data["digest"] = b
	if b, err = json.Marshal(data); err == nil {
		r.ContentJSON = b
	}
	return r
}
