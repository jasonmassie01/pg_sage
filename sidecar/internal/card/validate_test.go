package card_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/urgency"
)

func good() card.Card {
	return card.Card{ID: "duplicate_index:shop:public.orders", Kind: card.Issue,
		Database: "shop", Urgency: urgency.Tidy, Title: "orders has two copies of the same index",
		Effect: "Each write updates both, for no gain.", Todo: "Press Do it to remove one.",
		Who: card.You, Undo: "Undo builds it again.", Object: "public.orders",
		Buttons: []card.Button{{Label: "Do it", Do: "approve"}, {Label: "Not now", Do: "later"}}}
}

type badCard struct {
	edit func(*card.Card)
	want string
}

func words(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }

func TestValidateRejects(t *testing.T) {
	if err := card.Validate(good()); err != nil {
		t.Fatalf("the good card fails: %v", err)
	}
	for _, cases := range []map[string]badCard{badSizes(), badFields(), badButtons(),
		badUndos(), badQuestions()} {
		for name, tc := range cases {
			c := good()
			tc.edit(&c)
			err := card.Validate(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: got %v, want %q", name, err, tc.want)
			}
		}
	}
}

func badSizes() map[string]badCard {
	return map[string]badCard{
		"13 words in the title": {func(c *card.Card) { c.Title = words(13) }, "title words: 13"},
		"71 characters": {func(c *card.Card) { c.Title = strings.Repeat("a", 71) },
			"title characters: 71"},
		"26 words in a sentence": {func(c *card.Card) { c.Effect = words(26) + "." },
			"words in one sentence: 26"},
		"51 words": {func(c *card.Card) {
			c.Title, c.Effect, c.Sure = words(12), words(20)+".", words(9)+"."
		}, "words: 51"},
		"6 sentences": {func(c *card.Card) { c.Effect = "One. Two. Three. Four." },
			"sentences after the title: 6"},
		"hard to read": {func(c *card.Card) {
			c.Effect = "Continuous administrative investigation necessitates authorization."
		}, "reading grade"},
		"open placeholder": {func(c *card.Card) { c.Effect = "It takes {size}." }, "{size}"},
		"someone else's name": {func(c *card.Card) { c.Effect = "It also blocks order_items." },
			"order_items"},
	}
}

func badFields() map[string]badCard {
	date := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	return map[string]badCard{
		"no title":    {func(c *card.Card) { c.Title = " " }, "title is empty"},
		"no effect":   {func(c *card.Card) { c.Effect = "" }, "effect is empty"},
		"no todo":     {func(c *card.Card) { c.Todo = "" }, "todo is empty"},
		"no database": {func(c *card.Card) { c.Database = "" }, "database is empty"},
		"no id":       {func(c *card.Card) { c.ID = "" }, "id is empty"},
		"todo without a verb": {func(c *card.Card) { c.Todo = "The spare copy can go." },
			"start with a verb"},
		"two sentences in sure": {func(c *card.Card) { c.Sure = "We checked. Twice." },
			"more than one sentence"},
		"unknown kind":    {func(c *card.Card) { c.Kind = "finding" }, `kind "finding"`},
		"unknown who":     {func(c *card.Card) { c.Who = "dba" }, `who "dba"`},
		"unknown urgency": {func(c *card.Card) { c.Urgency = "critical" }, `urgency "critical"`},
		"issue without urgency": {func(c *card.Card) { c.Urgency = "" },
			"an issue needs an urgency"},
		"incident that waits": {func(c *card.Card) { c.Kind = card.Incident }, "always Act now"},
		"plan without a date": {func(c *card.Card) { c.Urgency = urgency.Plan },
			"a date or a horizon"},
		"date and horizon": {func(c *card.Card) { c.By, c.Horizon = &date, "this week" },
			"only used when there is no date"},
		"doing without pg_sage": {func(c *card.Card) { c.Doing = "The session does nothing." },
			"only for what pg_sage did"},
		"no undo for a change": {func(c *card.Card) { c.Undo = "" }, "if it can be undone"},
	}
}

func badButtons() map[string]badCard {
	return map[string]badCard{
		"four buttons": {func(c *card.Card) {
			c.Buttons = append(c.Buttons, card.Button{Label: "A", Do: "open"},
				card.Button{Label: "B", Do: "open"})
		}, "4 buttons"},
		"same button twice": {func(c *card.Card) { c.Buttons[1].Label = "Do it" }, "used twice"},
		"todo without its button": {func(c *card.Card) { c.Todo = "Press Try again." },
			"a button that is not there"},
		"no undo for a session": {func(c *card.Card) {
			c.Undo, c.Buttons[0].Do = "", "end_session"
		}, "if it can be undone"},
		"dead button": {func(c *card.Card) { c.Buttons[1].Do = "" }, "does nothing known"},
		"banned button": {func(c *card.Card) { c.Buttons[0].Label = "Approve action" },
			"banned in button"},
	}
}

// final is a card with a change that cannot be undone.
func final() card.Card {
	c := good()
	c.Undo, c.Todo = "This cannot be undone.", "Press End that session."
	c.Buttons[0] = card.Button{Label: "End that session", Do: "end_session", Confirm: &card.Confirm{
		Title: "End the session of shop?", Lines: []string{"Its work is lost."},
		Yes: "End that session", No: "No"}}
	return c
}

func badUndos() map[string]badCard {
	return map[string]badCard{
		"undo in other words": {func(c *card.Card) { c.Undo = "This is final." },
			"must say if it can be undone"},
		"developer's work done here": {func(c *card.Card) {
			c.Who, c.Undo = card.Developer, "pg_sage cannot undo this."
		}, "must say if it can be undone"},
		"developer's sentence for you": {func(c *card.Card) { c.Undo = "pg_sage cannot undo this." },
			"only for work of a developer"},
		"session with an undo": {func(c *card.Card) { *c = final(); c.Undo = "Undo starts it." },
			"ending a session cannot be undone"},
		"session that only pg_sage cannot bring back": {func(c *card.Card) {
			*c = final()
			c.Undo = "pg_sage will not start it again, but you can."
		}, "ending a session cannot be undone"},
		"pg_sage will not, and nobody can": {func(c *card.Card) {
			*c = final()
			c.Buttons[0].Do, c.Undo = "approve", "pg_sage will not turn it off again."
		}, "must say if it can be undone"},
		"the person's undo behind Do it": {func(c *card.Card) {
			c.Undo = "pg_sage will not turn it off again, but you can."
		}, "needs a button that names it"},
		"index without its name": {func(c *card.Card) {
			c.Details.SQL = []string{`DROP INDEX CONCURRENTLY "public"."a_b";`}
			c.Names = "Removes a_b_old, keeps a_c."
		}, `the index "a_b"`},
		"new unique index without its name": {func(c *card.Card) {
			c.Details.SQL = []string{`CREATE UNIQUE INDEX "x""y" ON "public"."orders" ("id");`}
		}, `the index "x\"y"`},
		"rebuilt index without its name": {func(c *card.Card) {
			c.Details.SQL = []string{"ANALYZE;", `REINDEX INDEX CONCURRENTLY "s"."a_b";`}
		}, `the index "a_b"`},
		"final behind Do it": {func(c *card.Card) { c.Undo = "This cannot be undone." },
			"needs a button that names it"},
		"final without a question": {func(c *card.Card) { *c = final(); c.Buttons[0].Confirm = nil },
			"must ask once more"},
		"undoable behind another name": {func(c *card.Card) {
			c.Buttons[0].Label, c.Todo = "Remove one", "Press Remove one."
		}, `is "Do it", not "Remove one"`},
		"never on Act now": {func(c *card.Card) {
			c.Urgency, c.Buttons[1] = urgency.Now, card.Button{Label: "Never here", Do: "never"}
		}, `does not offer "Never here"`},
		"later on a pile-up": {func(c *card.Card) {
			*c = final()
			c.Kind, c.Urgency = card.Incident, urgency.Now
		}, `does not offer "Not now"`},
	}
}

func badQuestions() map[string]badCard {
	ask := func(edit func(*card.Confirm)) func(*card.Card) {
		return func(c *card.Card) { *c = final(); edit(c.Buttons[0].Confirm) }
	}
	return map[string]badCard{
		"question without a title": {ask(func(q *card.Confirm) { q.Title = " " }),
			"needs a title and a line"},
		"question without a line": {ask(func(q *card.Confirm) { q.Lines = nil }),
			"needs a title and a line"},
		"question without a yes": {ask(func(q *card.Confirm) { q.Yes = "" }),
			"two different answers"},
		"question without a safe answer": {ask(func(q *card.Confirm) { q.No = "" }),
			"two different answers"},
		"question with one answer": {ask(func(q *card.Confirm) { q.No = q.Yes }),
			"two different answers"},
		"question of 71 characters": {ask(func(q *card.Confirm) { q.Title = strings.Repeat("a", 71) }),
			"second question has 71 characters"},
		"question with a banned word": {ask(func(q *card.Confirm) { q.Lines[0] = "The pid ends." }),
			"banned in the second question: pid"},
		"question with 26 words": {ask(func(q *card.Confirm) { q.Lines[0] = words(26) + "." }),
			"sentence of the second question: 26"},
	}
}

// TestUndoForms: the ways to say what happens to a change afterwards.
func TestUndoForms(t *testing.T) {
	long := final()
	long.Undo = "This cannot be undone: its unsaved work is lost."
	long.Buttons[0].Confirm.Title = strings.Repeat("a", card.MaxTitleRunes)
	long.Buttons[0].Confirm.Lines[0] = words(card.MaxSentenceWords) + "."
	upkeep := good()
	upkeep.Undo = "This changes no data, so there is nothing to undo."
	developer := good()
	developer.Who, developer.Undo = card.Developer, "pg_sage cannot undo this."
	developer.Todo = "Ask a developer to change the search."
	developer.Buttons = []card.Button{{Label: "Copy for my coding agent", Do: "copy"}}
	yours := good()
	yours.Undo = "pg_sage will not turn it off again, but you can: the command is in Details."
	yours.Todo = "Turn it on again."
	yours.Buttons[0] = card.Button{Label: "Turn it on", Do: "approve", Confirm: &card.Confirm{
		Title: "Turn it on?", Lines: []string{"Postgres then does it."}, Yes: "Turn it on", No: "No"}}
	plan := final()
	plan.Urgency, plan.Horizon = urgency.Plan, "this week"
	checking := good()
	checking.Kind, checking.Urgency, checking.Doing = card.Change, urgency.None, card.Checking
	checking.Todo, checking.Who = card.NothingToDo, card.PgSage
	checking.Buttons = []card.Button{{Label: "Undo", Do: "undo"}}
	for name, c := range map[string]card.Card{"final": final(), "final, with a reason": long,
		"upkeep": upkeep, "developer": developer, "only the person can": yours,
		"an idle session may wait": plan,
		"a change that is checked": checking} {
		if err := card.Validate(c); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestOperations: the shared list, and nothing else.
func TestOperations(t *testing.T) {
	for _, do := range strings.Fields("approve later never undo copy open answer recheck retry " +
		"end_session cancel bring_back decline") {
		c := final()
		c.Undo = "This cannot be undone."
		c.Buttons = append(c.Buttons, card.Button{Label: "Other", Do: do,
			Confirm: c.Buttons[0].Confirm})
		if err := card.Validate(c); err != nil {
			t.Errorf("%s: %v", do, err)
		}
	}
	c := final()
	c.Buttons[1].Do = "execute"
	if err := card.Validate(c); err == nil {
		t.Error("an operation that nobody knows is accepted")
	}
}

func TestNotNow(t *testing.T) {
	const week = 7 * 24 * time.Hour
	for u, want := range map[urgency.Urgency]time.Duration{urgency.Now: time.Hour,
		urgency.Plan: week, urgency.Tidy: week, urgency.None: week} {
		if got := card.NotNow(u); got != want {
			t.Errorf("%q: quiet for %s, want %s", u, got, want)
		}
	}
}

// TestLimitsAreInclusive builds a card with exactly 12 title words, 25 words
// in one sentence, 50 words and 5 sentences.
func TestLimitsAreInclusive(t *testing.T) {
	c := good()
	c.Title, c.Effect, c.Doing = words(12), words(25)+".", "pg_sage "+words(2)+"."
	c.Todo, c.Sure, c.Undo = "Press Do it.", words(4)+".", "Undo "+words(2)+"."
	got := card.Measure(c)
	got.Grade, got.TitleRunes = 0, 0
	if want := (card.Size{TitleWords: 12, Words: 50, Sentences: 5, LongestSentence: 25}); got != want {
		t.Fatalf("measured %+v, want %+v", got, want)
	}
	if err := card.Validate(c); err != nil {
		t.Errorf("a card at the limits fails: %v", err)
	}
}

func TestLint(t *testing.T) {
	names := []string{"shop", "public.order_items", "order_items", "case"}
	for text, want := range map[string]string{
		"The finding and two Findings":     "finding|Findings",
		"Blast  radius is small":           "Blast  radius",
		"WAL fills the disk":               "WAL",
		"The sequence is full":             "sequence",
		"See AP-11, D7, L2 and G-M1":       "AP-11|D7|L2|G-M1",
		"Set trust.level now":              "trust.level",
		"Set max_wal_size now":             "max_wal_size",
		"Two classes of values":            "classes|values",
		"Severities and a severity":        "Severities|severity",
		"order_items is slow":              "",
		"order_items_old is slow":          "order_items_old",
		"The table case is slow":           "",
		"pg_sage works. It is 1.5 GB.":     "",
		"Showcase, wallet and fractioning": "",
		"In {hours} hours":                 "{hours}",
	} {
		if got := strings.Join(card.Lint(text, names...), "|"); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// TestEveryBannedWord spells out the lists of chapter 02 once more.
func TestEveryBannedWord(t *testing.T) {
	list := "finding,case,signal,condition,recommendation,candidate,proposal,action,request," +
		"queue item,trust level,execution mode,autonomy level,L0,L4,class,tier,ramp,promotion," +
		"demerit,handoff,severity,risk tier,rollback,inverse,forward fix,verdict,outcome," +
		"verification,ledger,value,posture,recoverability,restore drill,sidecar,Inbox,Review," +
		"Fleet,custodian,parked,withheld,envelope,blast radius,bloat,sequence,multixact," +
		"wraparound,WAL,checkpoint,HypoPG,relation,operator class,collation,predicate,GUC,pid," +
		"snake_case,trust.level,AP-11,D7,L2,G-M1"
	for _, w := range strings.Split(list, ",") {
		if got := card.Lint("The " + w + " is here."); len(got) == 0 {
			t.Errorf("%q is not caught", w)
		}
	}
}

// TestGrade compares with texts whose grades were computed by another script;
// they are approximate.
func TestGrade(t *testing.T) {
	for text, limits := range map[string][2]float64{
		"XID wraparound risk detected: relation public.orders autovacuum lag exceeds " +
			"autovacuum_freeze_max_age threshold; remediation candidate available pending " +
			"policy gate evaluation.": {15, 30},
		"We fixed a slow page. Order search took 4 seconds. It now takes 0.2 seconds. We " +
			"added an index at 2:14 am and checked it for an hour. You do not need to do " +
			"anything. You can undo it until 28 June.": {0, 4},
		"The cat sat on the mat.": {-2, 0},
		"":                        {0, 0},
	} {
		if g := card.Grade(text); g < limits[0] || g > limits[1] {
			t.Errorf("grade %.1f, want %v: %q", g, limits, text)
		}
	}
}

func TestPush(t *testing.T) {
	c := good()
	if got, want := card.Push(c, time.UTC), "shop: orders has two copies of the same index. "+
		"Press Do it to remove one."; got != want {
		t.Errorf("push %q, want %q", got, want)
	}
	c.Todo = strings.Repeat("Press ", 12)
	if got := card.Push(c, time.UTC); !strings.HasSuffix(got, "same index. Tidy up.") {
		t.Errorf("a long instruction is not replaced by the urgency: %q", got)
	}
	for title := 1; title <= card.MaxTitleRunes; title++ {
		for database := 1; database <= 63; database++ {
			c.Title, c.Database = strings.Repeat("é", title), strings.Repeat("d", database)
			got := card.Push(c, time.UTC)
			if utf8.RuneCountInString(got) > card.MaxPush || !strings.Contains(got, c.Title) {
				t.Fatalf("title %d, database %d: %q", title, database, got)
			}
		}
	}
}

func TestWhen(t *testing.T) {
	chicago := time.FixedZone("CST", -6*3600)
	late := time.Date(2027, 1, 3, 2, 0, 0, 0, time.UTC)
	for want, c := range map[string]card.Card{
		"Act now":            {Urgency: urgency.Now, By: &late},
		"Tidy up":            {Urgency: urgency.Tidy},
		"Plan by 2 Jan 2027": {Urgency: urgency.Plan, By: &late},
		"Plan this week":     {Urgency: urgency.Plan, Horizon: "this week"},
		"":                   {Kind: card.Change},
	} {
		if got := card.When(c, chicago); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	plain := card.Card{Database: "shop", Title: "Done", Todo: card.NothingToDo, Effect: "Fine."}
	if got := card.CLI(plain, chicago); got != "shop  Done. You don't need to do anything." {
		t.Errorf("CLI line %q", got)
	}
	if got := card.Home(plain, chicago); got != "Done\nFine.\nYou don't need to do anything." {
		t.Errorf("home text %q", got)
	}
}
