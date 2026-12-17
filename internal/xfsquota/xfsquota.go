// Package xfsquota sets XFS project IDs and project quota limits with the
// kernel's own interfaces: ioctl(FS_IOC_FSGETXATTR/FSSETXATTR) and quotactl.
// No program (xfs_quota, xfs_io) is started.
package xfsquota

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Constants from <linux/fs.h>, <linux/dqblk_xfs.h> and <linux/quota.h>.
const (
	fsIocFsgetxattr = 0x801C581F
	fsIocFssetxattr = 0x401C5820

	// XflagProjinherit makes new entries in a directory take its project ID.
	XflagProjinherit = 0x200

	qXgetquota = 0x5803
	qXsetqlim  = 0x5804

	xqmPrjquota = 2 // XQM_PRJQUOTA

	fsDquotVersion = 1
	xfsProjQuota   = 2 // XFS_PROJ_QUOTA

	fsDqBsoft = 4
	fsDqBhard = 8

	// BlockSize is the unit of the block limits in struct fs_disk_quota.
	BlockSize = 512
)

// fsxattr is struct fsxattr, 28 bytes.
type fsxattr struct {
	Xflags     uint32
	Extsize    uint32
	Nextents   uint32
	Projid     uint32
	Cowextsize uint32
	Pad        [8]byte
}

// diskQuota is struct fs_disk_quota, 112 bytes.
type diskQuota struct {
	Version   int8
	Flags     int8
	Fieldmask uint16
	ID        uint32
	BlkHard   uint64
	BlkSoft   uint64
	InoHard   uint64
	InoSoft   uint64
	Bcount    uint64
	Icount    uint64
	Itimer    int32
	Btimer    int32
	Iwarns    uint16
	Bwarns    uint16
	Padding2  int32
	RtbHard   uint64
	RtbSoft   uint64
	Rtbcount  uint64
	Rtbtimer  int32
	Rtbwarns  uint16
	Padding3  int16
	Padding4  [8]byte
}

// Sizes of the kernel structures, for the layout test.
const (
	SizeofFsxattr   = unsafe.Sizeof(fsxattr{})
	SizeofDiskQuota = unsafe.Sizeof(diskQuota{})
)

// Usage is what the kernel reports for one project.
type Usage struct {
	UsedBytes  uint64
	HardBytes  uint64 // 0: no limit
	SoftBytes  uint64
	UsedInodes uint64
}

func openDir(path string) (*os.File, error) {
	return os.OpenFile(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0) //nolint:gosec // G304: the path is a volume directory of the program; it is opened O_DIRECTORY|O_NOFOLLOW
}

// ProjectOfFile returns the project ID and the PROJINHERIT flag of an open
// file or directory.
func ProjectOfFile(f *os.File) (projid uint32, inherit bool, err error) {
	var a fsxattr
	if err := ioctl(f.Fd(), fsIocFsgetxattr, unsafe.Pointer(&a)); err != nil { //nolint:gosec // G103: the argument of the ioctl/quotactl system call: the kernel reads and writes this struct, there is no other way to call it
		return 0, false, fmt.Errorf("FS_IOC_FSGETXATTR %s: %w", f.Name(), err)
	}
	return a.Projid, a.Xflags&XflagProjinherit != 0, nil
}

// Project returns the project ID and the PROJINHERIT flag of a directory.
func Project(path string) (projid uint32, inherit bool, err error) {
	f, err := openDir(path)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = f.Close() }()
	return ProjectOfFile(f)
}

// SetProjectOfFile sets the project ID and PROJINHERIT on an open directory.
// It does nothing when both already match. Other flags are kept.
func SetProjectOfFile(f *os.File, projid uint32) error {
	var a fsxattr
	if err := ioctl(f.Fd(), fsIocFsgetxattr, unsafe.Pointer(&a)); err != nil { //nolint:gosec // G103: the argument of the ioctl/quotactl system call: the kernel reads and writes this struct, there is no other way to call it
		return fmt.Errorf("FS_IOC_FSGETXATTR %s: %w", f.Name(), err)
	}
	if a.Projid == projid && a.Xflags&XflagProjinherit != 0 {
		return nil
	}
	a.Projid = projid
	a.Xflags |= XflagProjinherit
	if err := ioctl(f.Fd(), fsIocFssetxattr, unsafe.Pointer(&a)); err != nil { //nolint:gosec // G103: the argument of the ioctl/quotactl system call: the kernel reads and writes this struct, there is no other way to call it
		return fmt.Errorf("FS_IOC_FSSETXATTR %s: %w", f.Name(), err)
	}
	return nil
}

// SetProject sets the project ID and PROJINHERIT on a directory.
func SetProject(path string, projid uint32) error {
	f, err := openDir(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return SetProjectOfFile(f, projid)
}

func ioctl(fd uintptr, req uintptr, arg unsafe.Pointer) error {
	_, _, e := unix.Syscall(unix.SYS_IOCTL, fd, req, uintptr(arg))
	if e != 0 {
		return e
	}
	return nil
}

func quotactl(cmd uintptr, dev string, id uint32, addr unsafe.Pointer) error {
	p, err := unix.BytePtrFromString(dev)
	if err != nil {
		return err
	}
	_, _, e := unix.Syscall6(unix.SYS_QUOTACTL, cmd<<8|xqmPrjquota, uintptr(unsafe.Pointer(p)), uintptr(id), uintptr(addr), 0, 0) //nolint:gosec // G103: the argument of the ioctl/quotactl system call: the kernel reads and writes this struct, there is no other way to call it
	if e != 0 {
		return e
	}
	return nil
}

// SetLimit sets the hard and the soft block limit of a project, in bytes.
// 0 removes the limit. The value is rounded down to 512-byte blocks, so the
// limit is never above what was asked. dev is the block device node of the
// file system.
func SetLimit(dev string, projid uint32, bytes uint64) error {
	q := diskQuota{
		Version:   fsDquotVersion,
		Flags:     xfsProjQuota,
		Fieldmask: fsDqBsoft | fsDqBhard,
		ID:        projid,
		BlkHard:   bytes / BlockSize,
		BlkSoft:   bytes / BlockSize,
	}
	if err := quotactl(qXsetqlim, dev, projid, unsafe.Pointer(&q)); err != nil { //nolint:gosec // G103: the argument of the ioctl/quotactl system call: the kernel reads and writes this struct, there is no other way to call it
		return fmt.Errorf("Q_XSETQLIM %s project %d: %w", dev, projid, err)
	}
	return nil
}

// GetUsage reads the limits and the usage of a project.
func GetUsage(dev string, projid uint32) (Usage, error) {
	var q diskQuota
	if err := quotactl(qXgetquota, dev, projid, unsafe.Pointer(&q)); err != nil { //nolint:gosec // G103: the argument of the ioctl/quotactl system call: the kernel reads and writes this struct, there is no other way to call it
		return Usage{}, fmt.Errorf("Q_XGETQUOTA %s project %d: %w", dev, projid, err)
	}
	return Usage{
		UsedBytes:  q.Bcount * BlockSize,
		HardBytes:  q.BlkHard * BlockSize,
		SoftBytes:  q.BlkSoft * BlockSize,
		UsedInodes: q.Icount,
	}, nil
}

// IsNoSpace reports whether err is ENOSPC. XFS returns ENOSPC, not EDQUOT,
// when a project quota is exceeded.
func IsNoSpace(err error) bool { return errors.Is(err, unix.ENOSPC) }
