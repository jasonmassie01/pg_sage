# Follow a change from approval to the scheduled digest

If your team approved a change yesterday, its verdict can arrive today. Look for the
database and action number in **Verified or reverted**. In pg_sage, open **Changes**
for that database and check the matching action in **In progress** or **History**.
A queued approval with the same number is a different record.

## What the digest tells you

| When you see | What to do |
| --- | --- |
| Regression or rollback failure | Inspect the latest recovery attempt before retrying. |
| Earlier work | Check the original action. The new change count excludes it. |
| Pending or inconclusive | Treat the effect as unconfirmed. |
| Incomplete digest | Check the named source and the Inbox for missing decisions. |
| Changed model gate | Confirm that the automation change matches your team's intent. |

Each database keeps its own action numbers. The activity window starts just after
the previous briefing and includes the current cutoff. The digest uses the same
bounded activity read as the Inbox. A decision that lands after the cutoff belongs
to a later briefing. **Did** counts executions. The verified count includes
improvements, unchanged measurements and regressions. A regression is named in
the headline, and unresolved recovery takes precedence in the limited item list.

**Saved** reports an estimate of credited DBA time. An action reversed or still
in recovery can remain in the history without contributing credit. A dollar estimate
uses your configured hourly rate. Late credit can appear next to its original action
without adding the execution or its time to today's totals. Use the
[value report](configuration.md#value-report) for net totals over a longer period.

## Check delivery separately

Read the latest stored briefing through
`GET /api/v1/briefings/latest?database=orders` or use
`GET /api/v1/briefings?database=orders&limit=10` for recent history.
Substitute the database you are authorized to inspect. Compare `content_json.digest`
with the same row's `delivery_status`. A fleet roll-up records one shared delivery
on the rows it covered.

| Receipt | Interpretation |
| --- | --- |
| `sent` | The sender reported success. For `stdout` this means a local write. |
| `queued` or `held` | Check quiet hours and the log for eventual delivery. |
| `muted` or `skipped` | Check mutes, selected routes, severity and dispatch settings. |
| `error` | Check the channel error and the Notifications log. |
| `suppressed_unchanged` | The digest was empty or repeated under the change-only policy. |
| No receipt | Delivery is unconfirmed. Check worker errors and logs. |

A provider acknowledgement does not establish that a person read the message.
A send failure does not change the recorded database verdict.

A channel named `stdout` can coexist with local output. When names collide the
notification receipt includes its channel number. A failed route lookup is distinct
from a deliberate opt-out. An operator can inspect attempts
through `GET /api/v1/notifications/log`. For one database, look for a `digest_ready`
entry whose `dedup_key` ends in the digest's `hash`. Check the channel ID and time
for the particular attempt. A fleet roll-up has one separate key beginning with
`digest:fleet:`. It will not match the individual database's hash.

## Why a daily message may be absent

The scheduled digest is an info-level `digest_ready` event. A setup test only checks
the test path. A routine action does not itself trigger an immediate digest. Review
both event and class rules under Notifications, along with
[quiet hours and mutes](configuration.md#quiet-hours-mutes-and-the-weekly-line).
An existing digest event or class rule, even a disabled one, prevents automatic
creation of a fallback route. Previously stored rules stay in place. Pagers and ticket
integrations are excluded from implicit digest routing.

There is no additional delivery schedule. A missed send does not replay a historical
briefing. An unchanged standing issue may be attempted again at the next scheduled
run when every notification destination failed. Inspect the stored briefing history
if the channel was down.
