package doctor

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/rolegrants"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

const titleTableRead = "Table statistics and plans"

func tableReadCheck(ctx context.Context, pool *pgxpool.Pool) Check {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	x, err := rolegrants.CheckTableRead(ctx, pool)
	if err != nil {
		return unknownCheck(IDTableRead, titleTableRead, "Could not check table access. "+err.Error())
	}
	c := Check{ID: IDTableRead, Title: titleTableRead, Status: StatusPass}
	c.Detail = fmt.Sprintf("Statistics and plans are readable for %d of %d tables.", x.Readable, x.Total)
	if x.Total == 0 {
		c.Detail = "No application tables to check."
	}
	if x.Missing+x.Hidden == 0 {
		return c
	}
	c.Status = StatusWarn
	c.Detail += " Index advice is limited for the rest."
	if x.Hidden > 0 {
		c.Detail += fmt.Sprintf(" Row security hides %d tables.", x.Hidden)
	}
	if x.Missing == 0 {
		return c
	}
	if x.Replica {
		c.Detail += " Review access on the primary."
		return c
	}
	c.Fix, _ = x.Script(rolegrants.ScriptOptions{})
	if c.Fix != "" {
		c.Detail += " Optional grants let pg_sage read table rows. Review with each owner first."
	} else {
		c.Detail += " Review missing grants with each owner."
	}
	return c
}

func parserCheck() Check {
	c := Check{ID: IDSQLParser, Title: "SQL parser", Status: StatusPass, Detail: "SQL parser available."}
	if !sqlast.Available() {
		c.Status = StatusWarn
		c.Detail = "This build has no SQL parser. Some fixes, clone tests and agent reads are off." +
			" Use an official release."
	}
	return c
}
