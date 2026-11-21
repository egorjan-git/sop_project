package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	if err := run(ctx); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	const usage = "Использование: collector channels | live | export (справка: <команда> -h)"
	if len(os.Args) == 1 || os.Args[1] == "-h" || os.Args[1] == "--help" {
		fmt.Println(usage)
		return nil
	}
	switch os.Args[1] {
	case "channels":
		return listChannels(ctx, os.Args[2:])
	case "live":
		return runLive(ctx, os.Args[2:])
	case "export":
		return runExport(ctx, os.Args[2:])
	default:
		return fmt.Errorf("неизвестная команда %q. %s", os.Args[1], usage)
	}
}

// преобразуем список ID из строки в множество
func parseIDs(raw string) (map[int64]bool, error) {
	result := make(map[int64]bool)

	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)

		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("invalid ID: %q", part)
		}

		result[id] = true
	}

	return result, nil
}
