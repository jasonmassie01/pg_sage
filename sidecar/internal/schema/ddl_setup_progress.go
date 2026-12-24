package schema

// Existing channels are grandfathered only for the setup checklist. A
// delivery error continues to appear until a successful attempt is logged.
const ddlSetupProgress = `
SET LOCAL lock_timeout = '5s';
ALTER TABLE sage.onboarding
    ADD COLUMN IF NOT EXISTS setup_skipped text[] NOT NULL DEFAULT '{}';
DO $receipt$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM information_schema.columns
                 WHERE table_schema='sage' AND table_name='notification_channels'
                 AND column_name='test_passed_at') THEN
    ALTER TABLE sage.notification_channels ADD COLUMN test_passed_at timestamptz;
    UPDATE sage.notification_channels SET test_passed_at='epoch';
  END IF;
END
$receipt$;`
