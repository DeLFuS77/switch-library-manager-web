package web

import (
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/diskfree"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/notify"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

const (
	// a volume of the library is short of space below this share of it free
	lowDiskPercent = 10
	// and it is fine again above this one, so a volume around the margin is not reported
	// again and again
	lowDiskRecoveredPercent = 12
	// but never with more than this free: 10% of a disk of 1 TB is still 100 GB, room for any
	// game, and the warning said it was short of space with 89 GB free
	lowDiskCeiling          = 50 << 30
	lowDiskRecoveredCeiling = 60 << 30
	// how long a measure of the volumes is kept
	diskCheckInterval = time.Minute
)

// LowDisk is a volume of the library short of free space.
type LowDisk struct {
	Folder  string
	Free    int64
	Total   int64
	Percent int
}

// diskWatch keeps the last measure of the volumes and the ones already reported.
type diskWatch struct {
	mutex    sync.Mutex
	checked  time.Time
	low      []LowDisk
	reported map[string]bool
}

// lowDisks lists the volumes of the library folders short of space (see shortOfSpace),
// measured at most once a minute; every volume is listed once, under its first folder.
func (web *Web) lowDisks() []LowDisk {
	if isDemoMode() {
		return nil
	}
	web.disks.mutex.Lock()
	defer web.disks.mutex.Unlock()
	if time.Since(web.disks.checked) < diskCheckInterval {
		return web.disks.low
	}
	web.disks.checked = time.Now()
	web.disks.low = measureLowDisks(foldersWithInbox(settings.ReadSettings(web.dataFolder)), lowDiskPercent, lowDiskCeiling)
	return web.disks.low
}

// librarySpace is the free space and the size of the disks of the library folders, each
// disk counted once.
func (web *Web) librarySpace() (int64, int64) {
	var free, total int64
	seen := map[[2]uint64]bool{}
	for _, folder := range foldersWithInbox(settings.ReadSettings(web.dataFolder)) {
		available, size, err := diskfree.Space(folder)
		if err != nil || size == 0 || seen[[2]uint64{available, size}] {
			continue
		}
		seen[[2]uint64{available, size}] = true
		free += int64(available)
		total += int64(size)
	}
	return free, total
}

// shortOfSpace tells a volume with less than percent of it free, and less than ceiling bytes.
func shortOfSpace(free uint64, total uint64, percent int, ceiling uint64) bool {
	return free*100 < total*uint64(percent) && free < ceiling
}

// measuredDisk is the space of the volume of a folder, as it was measured.
type measuredDisk struct {
	volume      string
	free, total uint64
}

// same tells whether two folders are on one disk: they give the same figures, or, as something can
// be written between both, almost the same ones on a volume of the same name. The name alone does
// not tell: on Windows, a disk can be a folder of another.
func (d measuredDisk) same(other measuredDisk) bool {
	if d.total != other.total {
		return false
	}
	return d.free == other.free || d.volume == other.volume && max(d.free, other.free)-min(d.free, other.free) < 1<<30
}

// measureLowDisks measures the volumes of the folders and lists the ones short of space: with
// less than percent free and less than ceiling bytes.
func measureLowDisks(folders []string, percent int, ceiling uint64) []LowDisk {
	low := []LowDisk{}
	seen := []measuredDisk{}
	for _, folder := range folders {
		free, total, err := diskfree.Space(folder)
		if err != nil || total == 0 {
			continue
		}
		disk := measuredDisk{volume: diskfree.Volume(folder), free: free, total: total}
		if slices.ContainsFunc(seen, disk.same) {
			continue
		}
		seen = append(seen, disk)
		if shortOfSpace(free, total, percent, ceiling) {
			low = append(low, LowDisk{Folder: filepath.Clean(folder), Free: int64(free), Total: int64(total), Percent: int(free * 100 / total)})
		}
	}
	return low
}

// checkDiskSpace sends a notification when a volume of the library becomes short of
// space; it is sent again only after the volume had room again. The scheduler calls it
// every minute.
func (web *Web) checkDiskSpace() {
	low := web.lowDisks()
	// the volumes reported stay so until they are above the higher margin
	stillLow := map[string]bool{}
	if len(low) > 0 || web.disks.anyReported() {
		for _, disk := range measureLowDisks(foldersWithInbox(settings.ReadSettings(web.dataFolder)), lowDiskRecoveredPercent, lowDiskRecoveredCeiling) {
			stillLow[disk.Folder] = true
		}
	}
	web.disks.mutex.Lock()
	if web.disks.reported == nil {
		web.disks.reported = map[string]bool{}
	}
	for folder := range web.disks.reported {
		if !stillLow[folder] {
			delete(web.disks.reported, folder)
		}
	}
	fresh := []LowDisk{}
	for _, disk := range low {
		if !web.disks.reported[disk.Folder] {
			web.disks.reported[disk.Folder] = true
			fresh = append(fresh, disk)
		}
	}
	web.disks.mutex.Unlock()
	// reported once the message went out: tried again while it cannot be sent
	if len(fresh) > 0 && !web.notifyLowDisks(fresh) {
		web.disks.mutex.Lock()
		for _, disk := range fresh {
			delete(web.disks.reported, disk.Folder)
		}
		web.disks.mutex.Unlock()
	}
}

func (d *diskWatch) anyReported() bool {
	d.mutex.Lock()
	defer d.mutex.Unlock()
	return len(d.reported) > 0
}

// notifyLowDisks reports the volumes short of space to the configured channels.
func (web *Web) notifyLowDisks(disks []LowDisk) bool {
	settingsObj := settings.ReadSettings(web.dataFolder)
	options := settingsObj.Notifications
	if !notify.Configured(options) {
		return false
	}
	lang := web.notificationLanguage(settingsObj.Language)
	items := []NotificationItem{}
	for _, disk := range disks {
		items = append(items, NotificationItem{Key: "disk:" + disk.Folder, Kind: "disk", Name: disk.Folder, Detail: i18n.Translatef(lang, "%v free (%v%%)", i18n.FormatSizeIn(lang, disk.Free), disk.Percent)})
	}
	title := i18n.Translate(lang, "Switch Library Manager: little free space left")
	text := ""
	for _, item := range items {
		text += "• " + i18n.Translatef(lang, "%v: %v", item.Name, item.Detail) + "\n"
	}
	text += i18n.Translate(lang, "Free space from the Space page of the app; compressions wait until there is room.")
	if err := notify.Send(options, title, text, items); err != nil {
		web.sugarLogger.Warnf("Failed to send notification: %v", err)
		return false
	}
	web.sugarLogger.Infof("Notification sent: little free space left on %d volume(s)", len(disks))
	return true
}

// roomToCompress tells whether the volume of a file can take its compressed copy, written
// beside it before the original is deleted: automatic compression waits otherwise.
func roomToCompress(path string, size int64) bool {
	free, err := diskfree.Free(filepath.Dir(path))
	return err != nil || int64(free) >= size+(64<<20)
}
