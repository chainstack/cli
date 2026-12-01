package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chainstack/cli/internal/chainstack"
	"github.com/chainstack/cli/internal/cloudapi"
)

// addLimitFlag adds --limit, which every list command has.
func addLimitFlag(cmd *cobra.Command, limit *int, noun string) {
	cmd.Flags().IntVar(limit, "limit", 0,
		fmt.Sprintf("return at most this many %s; 0 returns all (default: 0, all %s)", noun, noun))
}

// addWideFlag adds --wide, for more table columns.
func addWideFlag(cmd *cobra.Command, wide *bool) {
	cmd.Flags().BoolVar(wide, "wide", false, "show more table columns; --fields picks exact ones (default: off)")
}

func checkLimit(limit int) error {
	if limit < 0 {
		return chainstack.Invalid(fmt.Sprintf("--limit must be 0 or more, not %d", limit),
			"Pass a positive number, or leave --limit out to get every row.")
	}
	return nil
}

// enumCompletion completes a flag with a fixed set of values.
func enumCompletion(cmd *cobra.Command, flag string, values ...string) {
	if err := cmd.RegisterFlagCompletionFunc(flag, func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return values, cobra.ShellCompDirectiveNoFileComp
	}); err != nil {
		panic("register " + flag + " flag completion: " + err.Error())
	}
}

// warnIfMiscounted warns when a list read to its end has a different number
// of rows than the API counted — rows added or removed while it was read, or
// pages the API repeated or skipped. It doesn't fail the command: the list
// can legitimately change between pages.
func (a *app) warnIfMiscounted(list cloudapi.RawList) {
	if list.Count == nil || *list.Count == len(list.Items) {
		return
	}
	got := fmt.Sprintf("%d rows", len(list.Items))
	if list.Duplicates > 0 {
		got += fmt.Sprintf(" (duplicates dropped: %d)", list.Duplicates)
	}
	a.printer().Warning("Got %s, but the API counted %d: the list may have changed while it was read. "+
		"Run the command again to check.", got, *list.Count)
}

// listProgress returns a context under which a list read shows its progress
// on stderr in a terminal — "Fetched 1,200 of 2,345 nodes…" — and a func that
// erases it, to call once the read returns.
func (a *app) listProgress(ctx context.Context, noun string) (progressCtx context.Context, done func()) {
	p := a.printer()
	progressCtx = cloudapi.WithListProgress(ctx, func(lp cloudapi.ListProgress) {
		if lp.Total >= lp.Rows {
			p.Progress("Fetched %s of %s %s…", chainstack.Thousands(lp.Rows), chainstack.Thousands(lp.Total), noun)
			return
		}
		p.Progress("Fetched %s %s…", chainstack.Thousands(lp.Rows), noun)
	})
	return progressCtx, p.ProgressDone
}

// printList prints API rows as a list; see chainstack.Printer.List.
func (a *app) printList(raws []json.RawMessage, hasMore bool, columns []chainstack.Column, wide bool, noun string) error {
	items, err := chainstack.ObjectsFromJSON(raws)
	if err != nil {
		return err
	}
	for _, item := range items {
		chainstack.WithoutPersonalData(item)
	}
	return a.printer().List(items, hasMore, columns, wide, noun)
}

// printResource prints one API resource with every field it has.
func (a *app) printResource(raw json.RawMessage, columns []chainstack.Column) error {
	obj, err := chainstack.ObjectFromJSON(raw)
	if err != nil {
		return err
	}
	chainstack.WithoutPersonalData(obj)
	return a.printer().Resource(obj, chainstack.RowsFor(obj, columns))
}

// matches reports whether an object's field equals want, ignoring case. An
// empty want matches everything.
func matches(obj *chainstack.Object, field, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	value, _ := obj.Get(field)
	return strings.EqualFold(chainstack.Display(value), want)
}
