package main

import (
	"context"
	"fmt"
	"time"

	"github.com/yaretsuo/gocloudengine/internal/config"
	"github.com/yaretsuo/gocloudengine/internal/database"
)

func runMigrate(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: app migrate <up|down|reset|version>")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	switch args[0] {
	case "up":
		if err := database.Up(ctx, db); err != nil {
			return err
		}
		fmt.Println("migrations applied")
	case "down":
		if err := database.GuardUploadRollback(ctx, db); err != nil {
			return err
		}
		if err := database.Down(ctx, db); err != nil {
			return err
		}
		fmt.Println("rolled back one migration")
	case "reset":
		if err := database.GuardUploadRollback(ctx, db); err != nil {
			return err
		}
		if err := database.Reset(ctx, db); err != nil {
			return err
		}
		fmt.Println("all migrations rolled back")
	case "version":
		v, dirty, err := database.Version(ctx, db)
		if err != nil {
			return err
		}
		if v == 0 {
			fmt.Println("no migrations applied")
			return nil
		}
		fmt.Printf("version=%d dirty=%t\n", v, dirty)
	default:
		return fmt.Errorf("unknown migrate command %q (want up, down, reset or version)", args[0])
	}
	return nil
}
