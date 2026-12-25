package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMessageHealthScopeFailureAndRecovery(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("UPDATE sage.notification_channels SET enabled=false")
	var id int
	err = tx.QueryRow(ctx, `INSERT INTO sage.notification_channels(name,type,databases)
  VALUES($1,'slack',ARRAY['orders']) RETURNING id`, fmt.Sprint(time.Now().UnixNano())).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	check := func(db, want string) {
		t.Helper()
		p, err := readMessageHealth(ctx, tx, []string{db})
		b, _ := json.Marshal(p)
		if err != nil || p.Code != want || strings.Contains(string(b), "secret") {
			t.Fatalf("%s want %q got %s %v", db, want, b, err)
		}
	}
	check("orders", "no_route")
	run(`INSERT INTO sage.notification_rules(channel_id,event,delivery_class)
      VALUES($1,'class:page','page')`, id)
	check("billing", "no_route")
	check("orders", "untested")
	send := `INSERT INTO sage.notification_log(channel_id,event,subject,status,error)
        VALUES ($1,'test','test',$2,'secret')`
	run(send, id, "error")
	check("orders", "delivery_failed")
	run(send, id, "sent")
	check("orders", "")
	run("UPDATE sage.notification_rules SET enabled=false WHERE channel_id=$1", id)
	check("orders", "no_route")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := readMessageHealth(ctx, tx, []string{"orders"}); err == nil {
		t.Fatal("lost query error")
	}
}
