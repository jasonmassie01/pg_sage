package modelpass

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// pass is one review's model pass: its seed and tools are built once and
// only read by its runs.
type pass struct {
	s         Settings
	d         Deps
	in        Input
	seed      []agentloop.Evidence
	tools     []agentloop.Tool
	ren       renamer
	tokens    map[string]string
	byID      map[string]candidate.Candidate
	kept      map[int]int
	droppedOf map[int][]agentloop.DroppedClaim
}

func newPass(s Settings, d Deps, in Input) (*pass, error) {
	seed, views, err := buildSeed(in)
	if err != nil {
		return nil, fmt.Errorf("build the model's evidence: %w", err)
	}
	if d.Budget.MaxSteps == 0 {
		d.Budget = BudgetFor(0)
	}
	if d.Protocol == "" {
		d.Protocol = agentloop.ProtocolAuto
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	p := &pass{s: s, d: d, in: in, seed: seed, tools: tools(in.Pack, views),
		ren: newRenamer(in.Pack.Pseudonyms), tokens: candidateTokens(in.Candidates),
		byID: map[string]candidate.Candidate{},
		kept: map[int]int{}, droppedOf: map[int][]agentloop.DroppedClaim{}}
	if d.ReadProbe != nil {
		p.tools = append(p.tools, agentloop.Tool{Name: "read_review_signal", Cost: 1,
			Description: "Read locks, vacuum or local index use, or query regression. " +
				"Regression gives two completed hours (prior, recent) and an overlapping " +
				"24-hour aggregate. A missing pair cannot establish a regression.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"topic":{"type":"string",
    "enum":["vacuum","locks","index_usage","regression"]}},
    "required":["topic"],"additionalProperties":false}`), Run: d.ReadProbe})
	}
	if d.ReadHistory != nil {
		p.tools = append(p.tools, historyTool(d))
	}
	for _, c := range in.Candidates {
		p.byID[c.ID] = c
	}
	return p, nil
}

func (p *pass) config(task string, final agentloop.Final) agentloop.Config {
	system := p.systemPrompt()
	if final.Name == refuteName {
		system = "Refute only kept candidates contradicted by evidence. Reserve the last turn for " +
			refuteName + ". Submit an empty refutations array if none qualify. " + reviewAnswerRules
	}
	cfg := agentloop.Config{System: system, Task: task, Tools: p.tools,
		Final: final, Seed: p.seed, Budget: p.d.Budget, Protocol: p.d.Protocol,
		Ground: nil, MaxClaims: maxItemClaims, Now: p.d.Now}
	return p.limitEvidence(cfg)
}

func (p *pass) rankConfig() agentloop.Config {
	return p.config(p.rankTask(), agentloop.Final{Name: finalName, Parameters: reviewSchema,
		Description: "Submit the ranked, attacked and linked candidates, hypotheses and " +
			"the report. Every entry's claims cite evidence aliases."})
}

// Every final tool checks prose against the evidence of its surviving claims.
const reviewAnswerRules = "Use only listed tools and SQL only in a listed history tool. " +
	"Never change or approve data. Return no SQL.\n" +
	"Use the seeded evidence first. Never repeat a read or fetch a candidate or section " +
	"just to confirm supplied facts. If a gap matters, group independent reads together " +
	"when possible. Submit promptly. Prefer one or two short claims per entry and at most " +
	"one brief hypothesis for each distinct risk. Avoid repeating the report.\n" +
	"Give each entry at least one and up to five distinct claims. Cite each in " +
	"evidence_ids using only issued evidence aliases (E1, E2), never fact paths. " +
	"Keep candidate_id, link IDs and rank in their structured fields. " +
	"Cite the candidate for reversibility and respect its reversible flag.\n" +
	"Keep claim text, title, kind, target, rationale, report text, attack and argument " +
	"qualitative. Omit names, digits, query IDs, aliases, durations and numeric predictions " +
	"from prose even if shown. Describe targets by role. Never spell out measurements.\n" +
	"Use 'Time per call increased between comparable windows.' only if both windows support it. " +
	"If no cited comparison is available say 'These observations lack a comparable prior " +
	"window.' Note workload shifts. Keep claims within the surveyed objects and times. " +
	"A zero count differs from a null or missing value. Give one metric per comparison. " +
	"Describe direction without asserting a zero baseline. Do not infer object purpose " +
	"from a name or machine role from local counters. Separate point samples from earlier " +
	"windows, local from replica use and predictions from measured outcomes. No sample can " +
	"exclude all blockers. Label possible causes as hypotheses and name a test. " +
	"Identify missing evidence and abstain when uncertain.\n" +
	"Use numbers only for a standalone observed index claim in exactly this form " +
	"'public.idx had 0 scans' or 'public.idx is 8192 bytes'. Copy the exact qualified name " +
	"and raw integer scans or size_bytes from the matching index/idx/ fact in scope. Cite " +
	"that fact's alias. A candidate alias alone cannot support a measurement.\n" +
	llm.UntrustedDataRule

func (p *pass) systemPrompt() string {
	if p.in.Discovery {
		return "Investigate query regressions, vacuum debt and index usage. " +
			"There are no candidates. Use an empty ranking. Compare available evidence, " +
			"check a competing explanation via bounded reads and consider parameter changes " +
			"or contention. Reserve the last turn for submit_review. Even if evidence is " +
			`insufficient, call submit_review with {"ranking":[]} to abstain. ` + reviewAnswerRules
	}
	return fmt.Sprintf("You are Sage Review's model for the PostgreSQL database %q. "+
		"pg_sage's deterministic generators proposed the candidates below. Rank the ones "+
		"worth doing, challenge their assumptions, link related ones, propose "+
		"hypotheses the generators missed and write one short text per dimension. ",
		p.in.Database) + reviewAnswerRules
}

func (p *pass) rankTask() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review of %q.", p.in.Database)
	if g := p.in.Grade; g != nil {
		fmt.Fprintf(&b, " Grade %s (rubric %s).", g.Overall, g.RubricVersion)
		for _, d := range g.Dimensions {
			fmt.Fprintf(&b, "\n- dimension %s: grade %s, score %v, coverage %v", d.Dimension,
				d.Letter, d.Score, d.Coverage)
		}
	}
	if p.in.Discovery {
		b.WriteString(" Identify a discriminating observation or abstain.")
		return b.String()
	}
	b.WriteString("\nCandidates (candidate_id is the candidate alias):")
	for _, c := range p.in.Candidates {
		fmt.Fprintf(&b, "\n- %s", p.tokens[c.ID])
	}
	b.WriteString("\nGive each candidate a positive integer rank starting at 1, " +
		"including drop and needs_evidence. Only keep counts as a vote to proceed. " +
		"For candidate_id and link endpoints, use the exact candidate alias " +
		"(for example E1). " +
		"Describe reversibility only as stated by the candidate's reversible flag.")
	return b.String()
}

// passResult is the pass's runs and, when done, its combined answer.
type passResult struct {
	runs   []runOutcome
	status report.PassStatus
	reason string
	done   int
	merged merged
}

// run executes the runs, checks each answer and combines them.
func (p *pass) run(ctx context.Context) passResult {
	if !p.d.SampleDeadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, p.d.SampleDeadline)
		defer cancel()
	}
	if p.s.Consensus == config.ReviewConsensusRefute && p.s.Runs > 1 {
		return p.runRefute(ctx)
	}
	runs := p.runMajority(ctx)
	answers := p.check(runs)
	res := passResult{runs: runs, done: len(answers)}
	need := p.s.Runs/2 + 1
	if len(answers) < need {
		res.status, res.reason = p.shortfall(runs, len(answers))
		return res
	}
	res.status, res.merged = report.PassDone, majority(answers, need)
	return res
}

// shortfall is why too few runs finished: a skip (budget, turned off)
// when any run was skipped, else a failure naming the first one.
func (p *pass) shortfall(runs []runOutcome, done int) (report.PassStatus, string) {
	for _, o := range runs {
		if o.status == StatusSkipped {
			return report.PassSkipped, o.reason
		}
	}
	why := ""
	for _, o := range runs {
		if o.status == StatusFailed {
			why = ": " + o.reason
			break
		}
	}
	return report.PassFailed, fmt.Sprintf("only %d of %d model runs finished%s", done,
		p.s.Runs, why)
}

// checked is one done run's checked answer.
type checked struct {
	attempt    int
	ranking    []rankItem
	links      []linkItem
	hypotheses []hypothesis
	reports    []reportItem
	rejected   []report.Rejected
	dropped    []agentloop.DroppedClaim
}

// check decodes and filters every done run's answer; a run whose answer
// does not decode becomes failed.
func (p *pass) check(runs []runOutcome) []checked {
	var out []checked
	for i := range runs {
		o := &runs[i]
		if o.status != StatusDone {
			continue
		}
		s, err := decodeReview(o.res.Final)
		if err != nil {
			o.status, o.reason = StatusFailed, clip(err.Error(), 1000)
			continue
		}
		out = append(out, p.checkAnswer(o, s))
	}
	return out
}

func (p *pass) checkAnswer(o *runOutcome, s submitted) checked {
	c := &checker{runID: p.in.RunID, attempt: o.attempt, evidence: o.res.Evidence,
		known: p.known(), tokens: p.tokens}
	a := checked{attempt: o.attempt, ranking: c.rankings(s.Ranking), links: c.links(s.Links),
		hypotheses: c.hypotheses(s.Hypotheses), reports: c.reports(s.Report)}
	a.rejected, a.dropped = c.rejected, append(append([]agentloop.DroppedClaim(nil),
		o.res.Dropped...), c.dropped...)
	p.kept[o.attempt], p.droppedOf[o.attempt] = c.kept, a.dropped
	return a
}

func (p *pass) known() map[string]map[string]bool {
	k := make(map[string]map[string]bool, len(p.byID))
	for id, candidate := range p.byID {
		k[id] = make(map[string]bool)
		for _, fact := range candidate.EvidenceIDs {
			k[id][p.ren.hideID(fact)] = true
		}
	}
	return k
}

// recordJSON is v as JSON for a stored run ("[]" when it cannot encode).
func recordJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil || string(raw) == "null" {
		return json.RawMessage("[]")
	}
	return raw
}
