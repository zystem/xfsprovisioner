// Package class reads the parameters of the StorageClass.
package class

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Params are the parameters of section 6.8 of the spec.
type Params struct {
	BasePath string
	Mode     fs.FileMode
	UID, GID int
	// MaxVolumeSize is bytes. 0 with MaxVolumePercent > 0 means a share of the
	// file system, resolved by the agent. Both zero: no limit besides the disk.
	MaxVolumeSize    uint64
	MaxVolumePercent float64
	OrphanTTL        time.Duration
	AckWait          time.Duration
	// MaxFileAge: 0 means files are never removed (the default).
	MaxFileAge time.Duration
	// The move of a volume to another node (SPEC 5.5).
	MovePasses    int           // passes while the pod runs, before the caller stops it
	MoveQuiet     time.Duration // how long no pod may use the volume before the last pass
	RollbackTTL   time.Duration // how long the old directory is kept after a move
	MoveBandwidth uint64        // bytes per second, 0 means no limit
}

// MinOrphanTTL is the shortest time a directory without a PV is kept, so that
// a reader can finish the files.
const MinOrphanTTL = 10 * time.Minute

// MinRollbackTTL is the shortest time the old directory of a moved volume is kept.
const MinRollbackTTL = 10 * time.Minute

// MinMaxFileAge is the shortest maxFileAge: a typo such as "30s" must not
// empty a volume.
const MinMaxFileAge = time.Hour

// Parse reads and checks the parameters. Unknown keys are an error: a typo
// would otherwise be silently ignored.
func Parse(p map[string]string, parseSize func(string) (uint64, error)) (Params, error) {
	out := Params{Mode: 0o770, MaxVolumePercent: 50, OrphanTTL: 15 * time.Minute, AckWait: 10 * time.Second,
		MovePasses: 2, MoveQuiet: 15 * time.Second, RollbackTTL: 24 * time.Hour}
	for k, v := range p {
		switch strings.ToLower(k) {
		case "basepath":
			if !filepath.IsAbs(v) || filepath.Clean(v) != v || v == "/" {
				return out, fmt.Errorf("basePath %q must be a clean absolute path below /", v)
			}
			out.BasePath = v
		case "mode":
			m, err := strconv.ParseUint(v, 8, 32)
			if err != nil || m > 0o777 {
				return out, fmt.Errorf("mode %q must be octal, at most 0777", v)
			}
			out.Mode = fs.FileMode(m)
		case "uid":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return out, fmt.Errorf("uid %q must be a number", v)
			}
			out.UID = n
		case "gid":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return out, fmt.Errorf("gid %q must be a number", v)
			}
			out.GID = n
		case "maxvolumesize":
			if s, ok := strings.CutSuffix(v, "%"); ok {
				f, err := strconv.ParseFloat(s, 64)
				if err != nil || f <= 0 || f > 100 {
					return out, fmt.Errorf("maxVolumeSize %q: a percent must be above 0 and at most 100", v)
				}
				out.MaxVolumePercent, out.MaxVolumeSize = f, 0
				break
			}
			n, err := parseSize(v)
			if err != nil {
				return out, fmt.Errorf("maxVolumeSize: %w", err)
			}
			out.MaxVolumeSize, out.MaxVolumePercent = n, 0
		case "orphanttl":
			d, err := time.ParseDuration(v)
			if err != nil || d < MinOrphanTTL {
				return out, fmt.Errorf("orphanTTL %q must be a duration of at least %s", v, MinOrphanTTL)
			}
			out.OrphanTTL = d
		case "maxfileage":
			d, err := time.ParseDuration(v)
			if err != nil || d < MinMaxFileAge {
				return out, fmt.Errorf("maxFileAge %q must be a duration of at least %s", v, MinMaxFileAge)
			}
			out.MaxFileAge = d
		case "ackwait":
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 || d > 2*time.Minute {
				return out, fmt.Errorf("ackWait %q must be a duration from 0 to 2m", v)
			}
			out.AckWait = d
		case "movepasses":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 10 {
				return out, fmt.Errorf("movePasses %q must be a number from 1 to 10", v)
			}
			out.MovePasses = n
		case "movequiet":
			d, err := time.ParseDuration(v)
			if err != nil || d < time.Second || d > 10*time.Minute {
				return out, fmt.Errorf("moveQuiet %q must be a duration from 1s to 10m", v)
			}
			out.MoveQuiet = d
		case "rollbackttl":
			d, err := time.ParseDuration(v)
			if err != nil || d < MinRollbackTTL {
				return out, fmt.Errorf("rollbackTTL %q must be a duration of at least %s", v, MinRollbackTTL)
			}
			out.RollbackTTL = d
		case "movebandwidth":
			n, err := parseSize(v)
			if err != nil {
				return out, fmt.Errorf("moveBandwidth: %w", err)
			}
			out.MoveBandwidth = n
		default:
			return out, fmt.Errorf("unknown StorageClass parameter %q", k)
		}
	}
	if out.BasePath == "" {
		return out, fmt.Errorf("basePath is required")
	}
	return out, nil
}

// MaxBytes resolves the largest allowed volume for a file system of fsSize bytes.
func (p Params) MaxBytes(fsSize uint64) uint64 {
	if p.MaxVolumeSize > 0 {
		return p.MaxVolumeSize
	}
	if p.MaxVolumePercent > 0 {
		return uint64(float64(fsSize) * p.MaxVolumePercent / 100)
	}
	return 0
}
