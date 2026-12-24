package store

// Preserve one previous count and its actual measurement time, never a grade
// history. A failed visit, incomplete zero or broken producer cannot clear a
// known exposure. A complete zero can. Strip reserved keys from callers.
// Lock the registration while checking the endpoint and updating the sweep.
// A delayed older visit may finish after a newer one. It cannot supersede it.
const saveObserveSQL = `/* pg_sage */
WITH target AS (
	SELECT m.id, m.updated_at, ` + observeStamp + ` AS stamp
	FROM sage.databases m
	WHERE m.id=$1 AND (NOT $9::bool OR (m.enabled AND m.tier='observe_only'
		AND m.host=$10 AND m.port=$11 AND m.database_name=$12))
	FOR SHARE
), saved AS (
	INSERT INTO sage.observe_sweeps AS prior
		(database_id,round_id,swept_at,status,error,letter,grade,duration_ms)
	SELECT id,$2,$3,$4,$5,$6,
	   ($7::jsonb - '_target' - '_previous') ||
	   CASE WHEN $9 OR $7::jsonb ? 'exposure_findings'
	        THEN jsonb_build_object('_target',stamp)
	        ELSE '{}'::jsonb END, $8
	FROM target
	ON CONFLICT (database_id) DO UPDATE SET
	    round_id=EXCLUDED.round_id, swept_at=EXCLUDED.swept_at,
	    status=EXCLUDED.status, error=EXCLUDED.error, letter=EXCLUDED.letter,
	    duration_ms=EXCLUDED.duration_ms,
	    grade=EXCLUDED.grade || CASE
	      WHEN prior.status='ok'
	        AND CASE WHEN prior.grade ? '_target'
	                 THEN prior.grade->>'_target'=(SELECT stamp FROM target)
	                 ELSE prior.swept_at >= (SELECT updated_at FROM target) END
	        AND jsonb_typeof(prior.grade->'exposure_findings')='number'
	        AND prior.grade->>'exposure_findings' ~ '^[0-9]{1,9}$'
	        AND (prior.grade->>'exposure_findings'<>'0' OR
	             (jsonb_typeof(prior.grade->'exposure_total')='number'
	              AND prior.grade->>'exposure_total' ~ '^[1-9][0-9]{0,8}$'
	              AND prior.grade->'exposure_complete'=prior.grade->'exposure_total'))
	      THEN jsonb_build_object('_previous',jsonb_build_object(
	            'count',prior.grade->'exposure_findings','at',prior.swept_at,
	            'target',(SELECT stamp FROM target)))
	      WHEN prior.grade#>>'{_previous,target}'=(SELECT stamp FROM target)
	      THEN jsonb_build_object('_previous',prior.grade->'_previous')
	      ELSE '{}'::jsonb END
	WHERE (EXCLUDED.swept_at,EXCLUDED.round_id) >= (prior.swept_at,prior.round_id)
)
SELECT EXISTS(SELECT 1 FROM target)`
