//go:build linux

package narwal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// The build cache holds what one instruction changed, addressed by a hash over
// everything that went into it. It is deliberately conservative: a missing piece
// of input means no entry, and a damaged entry means a rebuild with one line on
// stderr. A cache that is wrong once is worse than a cache that never hits.

// cacheEntry is the metadata beside a stored layer; the hash lets a damaged file
// be recognised instead of applied half-way.
type cacheEntry struct {
	Key  string `json:"key"`
	Kind string `json:"kind"` // "run" today; "copy" would be a second kind
	Step string `json:"step"` // the instruction, for a human reading the cache
	Size int64  `json:"size"`
	Hash string `json:"hash"` // sha256 of layer.tar
}

func buildCacheDir() string {
	return filepath.Join(storeRoot(), "build-cache")
}

// stepKey is the identity of one step: the chain of everything before it, the
// instruction itself, and the winning values of expanded build arguments.
func stepKey(chain, instruction string) string {
	h := sha256.New()
	io.WriteString(h, chain)
	io.WriteString(h, "\x00")
	io.WriteString(h, instruction)
	return hex.EncodeToString(h.Sum(nil))
}

// nextChain advances the chain hash with a step's key, so any change in an
// earlier step invalidates everything after it.
func nextChain(chain, key string) string {
	h := sha256.New()
	io.WriteString(h, chain)
	io.WriteString(h, "\x00")
	io.WriteString(h, key)
	return hex.EncodeToString(h.Sum(nil))
}

// baseChain is the head of the chain: the base image's own content decides.
func baseChain(rootfsDir string) string {
	h := sha256.New()
	cfg, err := os.ReadFile(filepath.Join(filepath.Dir(rootfsDir), "image.json"))
	if err != nil {
		// Without a readable configuration nothing about the base is known, so
		// the chain starts somewhere unique and no older entry can match.
		fmt.Fprintf(os.Stderr, "narwal build: base image without readable image.json, caching from here is off\n")
		io.WriteString(h, randomID())
		return hex.EncodeToString(h.Sum(nil))
	}
	h.Write(cfg)
	return hex.EncodeToString(h.Sum(nil))
}

// cacheLookup returns the layer for a key, or false. A damaged entry is reported
// and treated as a miss; it is never applied.
func cacheLookup(key string) (string, bool) {
	dir := filepath.Join(buildCacheDir(), key)
	meta, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return "", false
	}
	var e cacheEntry
	if err := json.Unmarshal(meta, &e); err != nil {
		fmt.Fprintf(os.Stderr, "narwal build: cache entry %s is unreadable (%v), rebuilding the step\n", key[:12], err)
		return "", false
	}
	layer := filepath.Join(dir, "layer.tar")
	sum, size, err := hashFile(layer)
	if err != nil || size != e.Size || sum != e.Hash {
		fmt.Fprintf(os.Stderr, "narwal build: cache entry %s does not match its checksum, rebuilding the step\n", key[:12])
		return "", false
	}
	return layer, true
}

// cacheStore writes an entry in one go: layer first, metadata last, so a crash
// leaves an entry that cacheLookup simply does not see.
func cacheStore(key, kind, step, layer string) error {
	dir := filepath.Join(buildCacheDir(), key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// The layer has to live inside the entry: a metadata file pointing at a
	// temporary tar is exactly the kind of half entry this cache must not have
	// (measured: the first version stored meta.json and no layer at all).
	target := filepath.Join(dir, "layer.tar")
	sum, size, err := hashFile(layer)
	if err != nil {
		return err
	}
	if err := os.Rename(layer, target); err != nil {
		if err := copyFileMode(layer, target, 0o644); err != nil {
			return err
		}
		os.Remove(layer)
	}
	e := cacheEntry{Key: key, Kind: kind, Step: step, Size: size, Hash: sum}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "meta.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "meta.json"))
}

// cacheWritable reports whether the cache directory can be used at all. A
// read-only store turns caching off instead of failing the build.
func cacheWritable() bool {
	dir := buildCacheDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	probe := filepath.Join(dir, ".probe")
	if err := os.WriteFile(probe, []byte("x"), 0o644); err != nil {
		return false
	}
	os.Remove(probe)
	return true
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// cachePrune removes entries nobody asked for by name: old ones first, until the
// cache is under the given size in bytes. It never removes what it cannot stat.
func cachePrune(maxBytes int64) (int, int64, error) {
	type entry struct {
		path string
		size int64
		mod  int64
	}
	var all []entry
	var total int64
	dirs, err := os.ReadDir(buildCacheDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		p := filepath.Join(buildCacheDir(), d.Name(), "layer.tar")
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		all = append(all, entry{path: filepath.Join(buildCacheDir(), d.Name()), size: info.Size(), mod: info.ModTime().UnixNano()})
		total += info.Size()
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mod < all[j].mod })
	removed, freed := 0, int64(0)
	for _, e := range all {
		if total <= maxBytes {
			break
		}
		if err := os.RemoveAll(e.path); err != nil {
			continue
		}
		total -= e.size
		freed += e.size
		removed++
	}
	return removed, freed, nil
}

// runCache is "narwal cache": list what is there, prune it by age once it grows
// past a budget. Pruning never touches an image, only the build cache.
func runCache(args []string, stdout, stderr *os.File) int {
	action := "ls"
	if len(args) > 0 {
		action = args[0]
		args = args[1:]
	}
	switch action {
	case "ls":
		dirs, err := os.ReadDir(buildCacheDir())
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Fprintln(stdout, "the build cache is empty")
				return 0
			}
			fmt.Fprintf(stderr, "narwal cache: %v\n", err)
			return 1
		}
		var count int
		var total int64
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			meta, err := os.ReadFile(filepath.Join(buildCacheDir(), d.Name(), "meta.json"))
			var e cacheEntry
			if err == nil {
				json.Unmarshal(meta, &e)
			}
			info, _ := os.Stat(filepath.Join(buildCacheDir(), d.Name(), "layer.tar"))
			size := int64(0)
			if info != nil {
				size = info.Size()
			}
			fmt.Fprintf(stdout, "%s  %8s  %s\n", d.Name()[:12], humanBytes(size), e.Step)
			count++
			total += size
		}
		fmt.Fprintf(stdout, "%d entries, %s\n", count, humanBytes(total))
		return 0
	case "prune":
		max := int64(512 << 20)
		if len(args) > 0 {
			var mib int64
			if _, err := fmt.Sscanf(args[0], "%d", &mib); err != nil || mib < 0 {
				fmt.Fprintf(stderr, "narwal cache prune: %q is not a size in MiB\n", args[0])
				return 2
			}
			max = mib << 20
		}
		removed, freed, err := cachePrune(max)
		if err != nil {
			fmt.Fprintf(stderr, "narwal cache: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "removed %d entries, freed %s\n", removed, humanBytes(freed))
		return 0
	default:
		fmt.Fprintf(stderr, "narwal cache: %q is not a command (ls, prune)\n", action)
		return 2
	}
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}
