package volume

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/zystem/xfsprovisioner/internal/xfsquota"
)

// UsageByProject reads the usage and limits of a project.
func (s *Store) UsageByProject(project uint32) (xfsquota.Usage, error) {
	return xfsquota.GetUsage(s.Dev, project)
}

// Remove deletes the directory of a volume and lifts its limit. It refuses a
// directory without the marker, with another PV's marker, or without a project
// of this agent. Nothing is followed outside the base: the removal goes through
// os.Root. The limit is set to 0 only after the files are gone and only when no
// other directory uses the project ID; a failed removal keeps the limit.
func (s *Store) Remove(name, pvUID string) error {
	if pvUID == "" {
		return errors.New("refusing to remove a directory without an owner")
	}
	if strings.ContainsAny(name, "/\x00") || name == "" || name == "." || name == ".." {
		return fmt.Errorf("bad directory name %q", name)
	}
	i, err := s.inspect(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if i.PVUID != pvUID {
		return fmt.Errorf("directory %s belongs to PV %q, not %q", name, i.PVUID, pvUID)
	}
	if i.Project < ProjectMin || i.Project > ProjectMax || i.Project == ProbeProject {
		return fmt.Errorf("directory %s has no project of this agent", name)
	}
	if err := s.root.RemoveAll(name); err != nil {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	all, err := s.Scan()
	if err != nil {
		return err
	}
	for _, o := range all {
		if o.Project == i.Project {
			return fmt.Errorf("project %d is still used by %s; its limit stays", i.Project, o.Name)
		}
	}
	return xfsquota.SetLimit(s.Dev, i.Project, 0)
}

// PruneOlder removes files, symbolic links and then empty directories inside a
// volume whose modification time is before cutoff. The volume directory itself
// stays. It returns the number of files and links removed.
func (s *Store) PruneOlder(name string, cutoff time.Time) (int, error) {
	if strings.ContainsAny(name, "/\x00") || name == "" || name == "." || name == ".." {
		return 0, fmt.Errorf("bad directory name %q", name)
	}
	sub, err := s.root.OpenRoot(name)
	if err != nil {
		return 0, err
	}
	defer func() { _ = sub.Close() }()
	var files, dirs []string
	err = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		info, err := d.Info() // lstat: a link is judged by itself
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !info.ModTime().Before(cutoff) {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
		} else {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var firstErr error
	for _, p := range files {
		if err := sub.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		n++
	}
	// Deepest first. A directory that is not empty stays.
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = sub.Remove(path.Clean(dirs[i]))
	}
	return n, firstErr
}
