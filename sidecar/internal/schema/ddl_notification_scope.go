package schema

// Backfill the summary receipt once, never during ordinary boot. New
// channels retain a null receipt until the first page rule is enabled.
const ddlNotificationScope = `
SET LOCAL lock_timeout = '5s';
ALTER TABLE sage.notification_channels
    ADD COLUMN IF NOT EXISTS databases text[] NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS summary_waiting boolean NOT NULL DEFAULT false;
DO $scope$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM information_schema.columns
                 WHERE table_schema='sage' AND table_name='notification_channels'
                 AND column_name='summary_sent_at') THEN
    ALTER TABLE sage.notification_channels ADD COLUMN summary_sent_at timestamptz;
    UPDATE sage.notification_channels SET summary_sent_at=now();
  END IF;
END
$scope$;
`
