package xfsquota

import "testing"

// The kernel structures must have these sizes, or the ioctl and quotactl
// calls read and write the wrong bytes.
func TestStructSizes(t *testing.T) {
	if SizeofFsxattr != 28 {
		t.Errorf("struct fsxattr is %d bytes, want 28", SizeofFsxattr)
	}
	if SizeofDiskQuota != 112 {
		t.Errorf("struct fs_disk_quota is %d bytes, want 112", SizeofDiskQuota)
	}
}

func TestConstants(t *testing.T) {
	if fsIocFsgetxattr != 0x801C581F || fsIocFssetxattr != 0x401C5820 {
		t.Error("ioctl numbers changed")
	}
	if qXgetquota != 0x5803 || qXsetqlim != 0x5804 || xqmPrjquota != 2 {
		t.Error("quotactl numbers changed")
	}
	if XflagProjinherit != 0x200 || fsDqBsoft != 4 || fsDqBhard != 8 {
		t.Error("flag values changed")
	}
}
