package schema

const ddlCheckReason = `
ALTER TABLE sage.review_producer_receipt
 ADD COLUMN IF NOT EXISTS reason text NOT NULL DEFAULT '';
`
