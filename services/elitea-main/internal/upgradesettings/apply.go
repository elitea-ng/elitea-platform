package upgradesettings

import (
	"context"
	"fmt"
	"log/slog"
)

// Apply makes the settings that the upgrade translated the ones the process
// reads. It loads what is stored, builds the Overlay, logs every variable that
// can be removed, and calls set for each variable of the Catalog whose value
// differs from the overlay's. Every later reader of the environment, the ones
// that read it once at start and the ones that read it per request, then sees
// one value.
//
// A database that holds nothing stored (a platform that was never upgraded) is
// left as it is.
func Apply(ctx context.Context, log *slog.Logger, q Querier, lookup Lookup, set func(name, value string, present bool) error) error {
	stored, err := Load(ctx, q)
	if err != nil {
		return fmt.Errorf("read the settings that the upgrade stored: %w", err)
	}
	if len(stored) == 0 {
		return nil
	}
	numbers, err := LoadProjectNumbers(ctx, q)
	if err != nil {
		return err
	}
	over, notes, err := OverlayWithNumbers(lookup, stored, numbers)
	if err != nil {
		return err
	}
	for _, n := range notes {
		if n.Info {
			log.Info("a setting is not set; the platform uses the default that the upgrade stored", "setting", n.Setting, "message", n.Message)
			continue
		}
		log.Warn("a setting was translated by the upgrade to GUIDs", "setting", n.Setting, "variable", n.Name, "message", n.Message)
	}
	for _, s := range Catalog() {
		for _, name := range s.Names {
			want, wantSet := over(name)
			have, haveSet := lookup(name)
			if want == have && wantSet == haveSet {
				continue
			}
			if err := set(name, want, wantSet); err != nil {
				return fmt.Errorf("apply the stored setting for %s: %w", name, err)
			}
		}
	}
	return nil
}
