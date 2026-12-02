package jukebox

import (
	"context"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/optimize"
)

// OpenGame opens the RomFS of a game: with its update (update "" for none) as the game reads it,
// when the build has the reader of NXDock and the files are NSP; else the RomFS of the base game
// alone.
func OpenGame(ctx context.Context, base, update string, titleID uint64) (*switchfs.GameRomfs, error) {
	if optimize.Built {
		files := []string{base}
		if update != "" && update != base {
			files = append(files, update)
		}
		if r, size, closeAll, err := optimize.OpenRomfs(ctx, files); err == nil {
			if g, err := switchfs.NewGameRomfs(r, size, closeAll); err == nil {
				return g, nil
			}
		}
	}
	return switchfs.OpenGameRomfs(ctx, base, titleID)
}
