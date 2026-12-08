package web

import (
	"encoding/csv"
	"encoding/json"
	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ExportFile struct {
	Type           string `json:"type"`
	Path           string `json:"path"`
	Size           int64  `json:"size"`
	Version        int    `json:"version"`
	DisplayVersion string `json:"displayVersion,omitempty"`
}

type ExportDlc struct {
	Id              string      `json:"id"`
	Name            string      `json:"name"`
	Status          string      `json:"status"`
	UpdateAvailable bool        `json:"updateAvailable,omitempty"`
	File            *ExportFile `json:"file,omitempty"`
}

type ExportTitle struct {
	Id             string `json:"id"`
	Name           string `json:"name"`
	Publisher      string `json:"publisher,omitempty"`
	Region         string `json:"region,omitempty"`
	ReleaseDate    string `json:"releaseDate,omitempty"`
	Version        string `json:"version,omitempty"`
	LocalUpdate    int    `json:"localUpdate"`
	LatestUpdate   int    `json:"latestUpdate"`
	UpdateMissing  bool   `json:"updateMissing"`
	UpdatesIgnored bool   `json:"updatesIgnored,omitempty"`
	DlcOwned       int    `json:"dlcOwned"`
	DlcMissing     int    `json:"dlcMissing"`
	Size           int64  `json:"size"`
	// the console of the game ("Switch" or "Switch 2"), the format of its file (NSP, NSZ, XCI,
	// XCZ, NUP, NX...), whether that file holds more titles than the game (its update or DLC, or
	// other games), and what the checks of the files found of all its titles: "Corrupted",
	// "Modified", "Unchecked" or "OK" (#244)
	Console      string       `json:"console"`
	Format       string       `json:"format,omitempty"`
	MultiContent bool         `json:"multiContent"`
	FileCheck    string       `json:"fileCheck"`
	Files        []ExportFile `json:"files"`
	Dlc          []ExportDlc  `json:"dlc"`
}

func exportFile(file *TitleFile) *ExportFile {
	if file == nil {
		return nil
	}
	return &ExportFile{Type: file.Type, Path: file.Path, Size: file.Size, Version: file.Version, DisplayVersion: file.DisplayVersion}
}

// exportDlcStatus is what the inventory says of a DLC: "owned", "ignored", "hidden" (a language
// pack in a language not chosen in Settings), "upcoming" (not out yet) or "missing". Only
// "missing" counts in dlcMissing, as on the page of the game (#200).
func exportDlcStatus(dlc TitleDlc) string {
	switch {
	case dlc.Owned:
		return "owned"
	case dlc.Ignored:
		return "ignored"
	case dlc.LanguageHidden:
		return "hidden"
	case dlc.ComesOut != 0:
		return "upcoming"
	}
	return "missing"
}

// getExport returns every game of the library, sorted by name.
func (web *Web) getExport() []ExportTitle {
	_, localDB := web.state.get()
	titles := []ExportTitle{}
	if localDB == nil {
		return titles
	}

	checks := web.libraryChecks(localDB)
	for _, local := range localDB.TitlesMap {
		if !local.BaseExist || local.File.Metadata == nil {
			continue
		}
		detail, ok := web.getTitleDetail(local.File.Metadata.TitleId, i18n.DEFAULT_LANGUAGE)
		if !ok {
			continue
		}

		title := ExportTitle{
			Id:             detail.Id,
			Name:           detail.Name,
			Publisher:      detail.Publisher,
			Region:         detail.Region,
			LocalUpdate:    detail.LocalUpdate,
			LatestUpdate:   detail.LatestUpdate,
			UpdateMissing:  detail.UpdateMissing && !detail.UpdatesIgnored,
			UpdatesIgnored: detail.UpdatesIgnored,
			DlcMissing:     detail.MissingDlc,
			Files:          []ExportFile{},
			Dlc:            []ExportDlc{},
		}
		if !detail.ReleaseDate.IsZero() {
			title.ReleaseDate = detail.ReleaseDate.Format("2006-01-02")
		}

		if detail.Base != nil {
			title.Version = detail.Base.DisplayVersion
			title.Files = append(title.Files, *exportFile(detail.Base))
		}
		for i := range detail.Updates {
			if i == 0 && detail.Updates[0].DisplayVersion != "" {
				title.Version = detail.Updates[0].DisplayVersion
			}
			title.Files = append(title.Files, *exportFile(&detail.Updates[i]))
		}

		for _, dlc := range detail.Dlc {
			if dlc.Owned {
				title.DlcOwned++
			}
			title.Dlc = append(title.Dlc, ExportDlc{Id: dlc.Id, Name: dlc.Name, Status: exportDlcStatus(dlc), UpdateAvailable: dlc.UpdateAvailable, File: exportFile(dlc.File)})
		}

		title.Console = "Switch"
		if detail.IsSwitch2() {
			title.Console = "Switch 2"
		}
		title.Format = exportFormat(local)
		// a NUP or NX tells its parts instead of what else it holds (see nupParts)
		title.MultiContent = local.MultiContent || (detail.Base != nil && (len(detail.Base.AlsoHolds) > 0 || len(detail.Base.Parts) > 1 || len(detail.Base.GamesInFile) > 1))
		title.FileCheck = exportFileCheck(checks.game(local))

		for _, file := range title.Files {
			title.Size += file.Size
		}
		for _, dlc := range title.Dlc {
			if dlc.File != nil {
				title.Size += dlc.File.Size
			}
		}

		titles = append(titles, title)
	}

	sort.Slice(titles, func(i, j int) bool {
		a, b := strings.ToLower(titles[i].Name), strings.ToLower(titles[j].Name)
		if a == b {
			return titles[i].Id < titles[j].Id
		}
		return a < b
	})
	return titles
}

// exportFormat is the format of the file of a game, by its extension: NSP, NSZ, XCI, XCZ, NUP,
// NX..., or "Split" for a game in parts.
func exportFormat(local *db.SwitchGameFiles) string {
	if local.IsSplit {
		return "Split"
	}
	return strings.ToUpper(strings.TrimPrefix(filepath.Ext(local.File.ExtendedInfo.FileName), "."))
}

// exportFileCheck is what the checks found of the titles of a game, the worst first.
func exportFileCheck(modified bool, corrupted bool, unchecked bool) string {
	switch {
	case corrupted:
		return "Corrupted"
	case modified:
		return "Modified"
	case unchecked:
		return "Unchecked"
	}
	return "OK"
}

func exportFileName(extension string) string {
	return "switch-library-" + time.Now().Format("2006-01-02") + "." + extension
}

func (web *Web) HandleExport() {
	var site templateSet
	var siteOnce sync.Once
	web.router.HandleFunc("/export/library-site.zip", func(w http.ResponseWriter, r *http.Request) {
		siteOnce.Do(func() { site = web.mustParseTemplates(web.embedFS, "resources/export/site.html") })
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(strings.TrimSuffix(exportFileName("zip"), ".zip")+"-web.zip"))
		if err := web.writeExportSite(w, site, web.requestLanguage(r)); err != nil {
			web.sugarLogger.Errorf("Exporting the web page failed: %v", err)
		}
	}).Methods("GET")

	web.router.HandleFunc("/export/library.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(exportFileName("json")))
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		encoder.Encode(web.getExport())
	}).Methods("GET")

	web.router.HandleFunc("/export/library.csv", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(exportFileName("csv")))
		// the byte order mark makes spreadsheet applications read the file as UTF-8
		w.Write([]byte{0xEF, 0xBB, 0xBF})

		writer := csv.NewWriter(w)
		writer.Write([]string{"Title ID", "Name", "Publisher", "Region", "Release date", "Version", "Local update",
			"Latest update", "Update missing", "DLC owned", "DLC missing", "Size (bytes)", "Base file",
			"Console", "Format", "Multi-content", "File check"})
		for _, title := range web.getExport() {
			baseFile := ""
			if len(title.Files) > 0 {
				baseFile = title.Files[0].Path
			}
			writer.Write([]string{
				title.Id, csvSafe(title.Name), csvSafe(title.Publisher), title.Region, title.ReleaseDate, csvSafe(title.Version),
				strconv.Itoa(title.LocalUpdate), strconv.Itoa(title.LatestUpdate), strconv.FormatBool(title.UpdateMissing),
				strconv.Itoa(title.DlcOwned), strconv.Itoa(title.DlcMissing), strconv.FormatInt(title.Size, 10), csvSafe(baseFile),
				title.Console, title.Format, strconv.FormatBool(title.MultiContent), title.FileCheck,
			})
		}
		writer.Flush()
	}).Methods("GET")
}

// csvSafe prevents spreadsheet applications from evaluating a cell as a formula
// (CSV injection), e.g. a game name starting with "=".
func csvSafe(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		return "'" + value
	}
	return value
}
