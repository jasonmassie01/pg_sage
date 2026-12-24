package card_test

import (
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
)

func ExampleHome() {
	entries, err := card.Catalogue()
	if err != nil {
		fmt.Println(err)
		return
	}
	e := entries[4] // id_counter
	c, err := card.Fill(e.Card, e.Sample, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(card.Home(c, time.UTC))
	fmt.Println(card.Push(c, time.UTC))
	// Output:
	// Plan this month: tickets is running out of ID numbers
	// At the limit, new rows in tickets cannot be saved.
	// Ask a developer to make the ID column bigger.
	// 88% of the numbers are used.
	// [Copy for my coding agent] [Show the steps] [Not now]
	// shop: tickets is running out of ID numbers. Ask a developer to make the ID column bigger.
}
