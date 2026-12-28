package panel

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
)

func AssetFingerprint(sources ...fs.FS) string {
	digest := sha256.New()
	for _, source := range sources {
		err := fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			content, err := fs.ReadFile(source, path)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(digest, "%s\x00%d\x00%s", path, len(content), content)
			return err
		})
		if err != nil {
			panic(fmt.Errorf("fingerprint embedded assets: %w", err))
		}
	}
	return hex.EncodeToString(digest.Sum(nil))
}
