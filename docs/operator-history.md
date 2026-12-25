# Check an earlier operator decision

Use an authorized read-only connection. Keep results on the database owner's system.
An empty result gives no assurance about earlier actions or the health of a replica.

## Who marked a missing copy as deliberately removed?

On the affected database, match the copy by kind, name, address and last observation.
The actor is the account that recorded the decision. The action records an answer.
It does not remove a server, stop replication or drop a slot.

```sql
SELECT kind, name, addr, last_seen, retired_at, actor
FROM sage.copy_retirements
WHERE db_name = current_database()
ORDER BY retired_at DESC
LIMIT 20;
```

Check live replication separately. A copy can return after being marked removed.

## What happened to a review scheduled before the upgrade?

On the control database, inspect the old fleet review records. Each member row belongs
to one review period. A scheduled review can still have no completion time. The old
monthly job has stopped. These rows remain subject to the existing retention policy.

```sql
SELECT p.id, p.period, p.status, p.finished_at, m.database_name,
       m.state, m.scheduled_at, m.reviewed_at
FROM sage.review_fleet_pass AS p
LEFT JOIN sage.review_fleet_member AS m ON m.pass_id = p.id
ORDER BY p.id DESC, m.database_name
LIMIT 50;
```

Use the recorded database name and period to investigate the historical decision.
For current work, check the latest database review and its evidence.
