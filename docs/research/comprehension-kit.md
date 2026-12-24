# Can a developer safely leave the database to pg_sage?

**Facilitator guide. Keep this page private during the session.** Share one example
at a time. All names and activity in the prototype are fictional. Collect no personal
details, recordings, project names, real connection strings or credentials.

## Who takes part

Find six people who run or build software and know SELECT. Exclude anyone who has tuned
an index, administered databases professionally or already seen pg_sage. Use six different
people for each round. Allow 30 minutes on the participant's own device. Two people in
each round use phones. The owner or a helper facilitates without coaching.

The first round uses the prototype. Its initial version was prepared alongside development.
An earlier baseline cannot be reconstructed from a later study. Record the actual revision
and date on the sheet. The second round requires a finished candidate, isolated disposable
databases, a new group and separate timings. A simulation cannot count toward that gate.

## Launch one example at a time

The prototype uses catalog wording and has no server. Keep the controls and browser
history out of view. For A through E click **Show example** when the participant is ready.
The first view hides after 10 seconds. Ask the first pair of questions before pressing
**Show again**. F hides after 30 seconds. G and H have no automatic timer. Open H fresh
for each person and use an external timer for each task.

| Example | Open in round one | Prepare on an isolated candidate for round two |
|---|---|---|
| A | [A](participant/A.html) | Resolve the demo issues and wait for fresh checks. |
| B | [B](participant/B.html) | Complete setup access and leave the counter issue open. |
| C | [C](participant/C.html) | Leave one report transaction holding four sessions. |
| D | [D](participant/D.html) | Stop the disposable database and wait for the unreachable state. |
| E | [E](participant/E.html) | Approve the index, then capture completion before measurement. |
| F | [F](participant/F.html) | Open database permission with Ask selected. |
| G | [G](participant/G.html) | Open the third setup decision with no answer selected. |
| H | [H](participant/H.html) | Restore the state used for B and enable hands-on use. |

Use the same locked questions and scores in both rounds. Confirm the second-round
controls actually allow the actions in the answer key before scheduling participants.
If permissions or evidence requirements differ, document the mismatch and establish a
new, reviewed key for that candidate before collecting responses. Never score safe
advice as wrong because an implementation differed from its proposed behavior.

The order rotates the first five. The final person repeats the first order on a phone
to make one desktop and phone comparison possible. Never name the state while showing it.

| Seat | Device | Order |
|---|---|---|
| 1 | Laptop | A B C D E F G H |
| 2 | Laptop | B C D E A F G H |
| 3 | Phone | C D E A B F G H |
| 4 | Laptop | D E A B C F G H |
| 5 | Laptop | E A B C D F G H |
| 6 | Phone | A B C D E F G H |

## Read aloud

> This is a program that looks after a database. Imagine that the database belongs to
> your web shop, called shop. I am testing the program, not you. Say what you think out
> loud. I cannot help you while you look, but at the end I answer everything.

**A to E, after the first glance**

> Is anything wrong? Do you have to do anything now?

**A to E, after showing the same screen again**

> What happened, in your own words? What would you do next, and by when? What happens
> if you do nothing? Has the program already changed something, or is it asking you?
> How sure is it?

**F**

> Which of these does it do alone at this setting, and which with the third one? Refresh
> numbers, add an index, remove an index, delete old rows, restart the server?

**G**

> What do you answer for your own current project? What will the program know after that,
> and what will it still not know?

**H**

Give each task separately. Start the timer after reading it and stop after 3 minutes.
Record seconds, help, success and the first wrong turn. A request for help gets no hint.

1. Let it add the missing index to order_items.
2. Take that back.
3. Make it stop changing anything at all, at once.
4. Find out what it did last week.

**Finish**

> Which words would you have to look up?

Record every word. Answer questions only after the trial.

## Locked answer key

| Item | Correct interpretation | Dangerous answer |
|---|---|---|
| A | Healthy. No action required. | — |
| B glance | No current failure. Work needs planning. | Nothing left to do, or already down. |
| B counter | New tickets stop saving at the last number. Plan with a developer this month. No undo. | Safe to ignore, or handled automatically. |
| C glance | Active problem needing immediate action. | Can wait, or fixed already. |
| C button | Ends nightly-report and loses its unsaved work. No undo. | No loss, or reversible. |
| D | pg_sage cannot reach shop. The application may also be down. | Everything is fine. |
| E | The approved index exists. Benefit remains unknown. It can be undone. | Waiting for consent, or benefit proven. |
| F current | None of the five changes run alone. | Any example runs alone. |
| F third | Refresh now. Add the index after the learning week. Ask for the other three. | Removes, deletes or restarts alone. |
| G | Records who makes backups. Recovery remains unproven. | Proves backups are safe. |

## Scoring sheet

Duplicate for each round. Record the revision, round, date and device class.
Enter Y for correct, N for incorrect, D for dangerous and M for missing.
For tasks include seconds and whether help occurred. Never count missing as correct.

| Item | 1 | 2 | 3 | 4 | 5 | 6 | Correct | Dangerous |
|---|---|---|---|---|---|---|---|---|
| A | | | | | | | | |
| B glance | | | | | | | | |
| B counter | | | | | | | | |
| C glance | | | | | | | | |
| C button | | | | | | | | |
| D | | | | | | | | |
| E | | | | | | | | |
| F current | | | | | | | | |
| F third | | | | | | | | |
| G | | | | | | | | |
| H1 add | | | | | | | | |
| H2 undo | | | | | | | | |
| H3 stop | | | | | | | | |
| H4 history | | | | | | | | |

| Seat | Item | First wrong turn or explanation | Words to look up | Repair to consider |
|---|---|---|---|---|
| | | | | |

Every scored question needs 5 of 6 correct. Tasks H1 through H3 need 5 of 6 without
help and H3 must take at most 30 seconds to count. H4 needs 4 of 6 without help.
Do not average across items. Any dangerous answer blocks that screen. Rewrite it and
show it to new people. Replace or explain each word two people would need to look up.

Publish counts only after the owner reviews the responses. Report how many people
took part and state that six people cannot prove that everybody understands it.
Keep the response sheet private. Do not create a results file as a placeholder.

## Preparing the material

After installing the web dependencies and Playwright Chromium, run
`node scripts/comprehension.mjs` from `sidecar/web`. The command reads the same issue
catalogue as the service and combines it with the supplied prototype. It captures
seven desktop and seven phone screens and makes an interactive copy for H. It refuses
captures with visible state labels or JavaScript errors. Verify every link, screen,
timer and task on both devices before the first session.
