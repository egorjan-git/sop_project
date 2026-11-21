package main

import (
	"context"
	"flag"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"zulip-collector/internal/source"
)

func listChannels(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("collector channels", flag.ContinueOnError)
	match := flags.String("match", "", "регулярное выражение для поиска по названию без учёта регистра")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("expected no positional arguments")
	}
	pattern, err := regexp.Compile("(?i)" + *match)
	if err != nil {
		return fmt.Errorf("-match: %w", err)
	}
	api, err := zulipFromEnv()
	if err != nil {
		return err
	}
	channels, err := api.PublicChannels(ctx)
	if err != nil {
		return err
	}
	slices.SortFunc(channels, func(a, b source.Channel) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, ch := range channels {
		if pattern.MatchString(ch.Name) {
			fmt.Printf("%d\t%s\n", ch.ID, ch.Name)
		}
	}
	return nil
}
