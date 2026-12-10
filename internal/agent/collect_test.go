package agent

import "testing"

func TestRealFS(t *testing.T) {
	real := []string{"ext4", "xfs", "btrfs", "zfs", "apfs", "ntfs", "vfat"}
	for _, fstype := range real {
		if !realFS(fstype) {
			t.Errorf("realFS(%q) = false; want true", fstype)
		}
	}
	virtual := []string{"tmpfs", "devtmpfs", "proc", "sysfs", "overlay", "squashfs", "devfs", "cgroup2"}
	for _, fstype := range virtual {
		if realFS(fstype) {
			t.Errorf("realFS(%q) = true; want false", fstype)
		}
	}
}

func TestCollectDisks(t *testing.T) {
	disks := collectDisks()
	if len(disks) == 0 {
		t.Fatal("no filesystems collected")
	}
	for _, d := range disks {
		if d.Mount == "" || d.Total == 0 {
			t.Errorf("invalid disk entry: %+v", d)
		}
	}
}
