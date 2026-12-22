// Command actions_and_datasets calls a platform action and runs a dataset query with the Go SDK.
//
// With ZAMP_BASE_URL and ZAMP_AUTH_TOKEN set it talks to that platform. Without them it starts the
// SDK's stub platform (package ztest) and talks to that, so it runs anywhere:
//
//	go run ./examples/actions_and_datasets
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/Zampfi/zamp-sdk/go/v2/actionexecutor"
	"github.com/Zampfi/zamp-sdk/go/v2/db/datasets"
	"github.com/Zampfi/zamp-sdk/go/v2/ztest"
)

func main() {
	ctx := context.Background()
	if os.Getenv("ZAMP_BASE_URL") == "" {
		stub := ztest.Start()
		defer stub.Close()
		stub.Handle("echo", func(r ztest.Request) ztest.Reply { return ztest.OK(map[string]any{"echoed": r.Params}) })
		stub.Handle(datasets.ActionExecuteSql, func(ztest.Request) ztest.Reply {
			return ztest.OK(map[string]any{"results": []any{map[string]any{"row_count": 2, "rows": []any{
				map[string]any{"id": 1, "amount": "120.50"}, map[string]any{"id": 2, "amount": "80.00"},
			}}}})
		})
		ctx = stub.Context(ctx)
		fmt.Println("no ZAMP_BASE_URL: using the SDK's stub platform at", stub.Server.URL)
	}

	// A platform action: durable by default (POST, then poll); ExecutionModeInline runs it in one round trip.
	var echoed struct {
		Echoed map[string]any `json:"echoed"`
	}
	if err := actionexecutor.Execute(ctx, "echo", map[string]any{"message": "hello"}, &echoed, actionexecutor.WithExecutionMode(actionexecutor.ExecutionModeInline)); err != nil {
		fmt.Fprintln(os.Stderr, "echo failed:", err)
		os.Exit(1)
	}
	fmt.Println("echo returned:", echoed.Echoed)

	// A dataset query: SQL text with positional arguments, one round trip, INLINE.
	rows, err := datasets.Execute(ctx, datasets.S(`SELECT id, amount FROM invoices WHERE status = $1::VARCHAR`, "open"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "query failed:", err)
		os.Exit(1)
	}
	var invoices []struct {
		ID     int    `json:"id"`
		Amount string `json:"amount"`
	}
	if err := datasets.DecodeRows(rows, &invoices); err != nil {
		fmt.Fprintln(os.Stderr, "decode failed:", err)
		os.Exit(1)
	}
	for _, inv := range invoices {
		fmt.Printf("invoice %d: %s\n", inv.ID, inv.Amount)
	}
}
