package switchfs

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

const (
	ContentMetaType_SystemProgram        = 1
	ContentMetaType_SystemData           = 2
	ContentMetaType_SystemUpdate         = 3
	ContentMetaType_BootImagePackage     = 4
	ContentMetaType_BootImagePackageSafe = 5
	ContentMetaType_Application          = 0x80
	ContentMetaType_Patch                = 0x81
	ContentMetaType_AddOnContent         = 0x82
	ContentMetaType_Delta                = 0x83
)

type Content struct {
	Text          string `xml:",chardata"`
	Type          string `xml:"Type"`
	ID            string `xml:"Id"`
	Size          string `xml:"Size"`
	Hash          string `xml:"Hash"`
	KeyGeneration string `xml:"KeyGeneration"`
}

type ContentMetaAttributes struct {
	TitleId              string `json:"title_id"`
	Version              int    `json:"version"`
	Type                 string `json:"type"`
	RequiredTitleVersion int    `json:"required_title_version"`
	Contents             map[string]Content
	Ncap                 *Nacp
	// set by the library when the NACP of a game or an update could not be read: the newest
	// generation of the keys then, plus one (0 in data cached before it was noted)
	NacpTriedKeys int `json:"nacp_tried_keys,omitempty"`
	// noted with NacpTriedKeys: the NACP was looked for with the title key of the ticket of the
	// package as well, which older versions did not (the control NCA of an update or of a game of
	// the eShop is under it); false in data cached before
	NacpTitleKeys bool `json:"nacp_title_keys,omitempty"`
	// for a package of a NUP: the bytes of the file its data takes, the data it shares with the
	// game counted with the game (see NupContainer.Metadata); 0 for any other file
	StoredSize int64 `json:"stored_size,omitempty"`
	// for a package of a NUP: whether Eglantine and Lichii open the NUP and can start its game,
	// the same for all its packages; nil for any other file
	Emulators *NupEmulators `json:"emulators,omitempty"`
	// for a game or an update in an NSP: whether its program is stored with the LZ4 of the
	// compressed storage of the NCA (firmware 12 and later), as tools that rebuild a game to stay
	// small once installed write it: it is compressed already. NcaLz4Read tells it was looked at,
	// false in data cached before
	NcaLz4     bool `json:"nca_lz4,omitempty"`
	NcaLz4Read bool `json:"nca_lz4_read,omitempty"`
	// how the file it is in keeps its NCA files (see FileFacts.Storage), the same for each title
	// of the file, noted by the library when it reads the file; "" when it was not read (a NUP,
	// data cached before, a file named only)
	Storage string `json:"storage,omitempty"`
	// the content ID of the metadata NCA of the title, from its name in the file, so a check that
	// finds that NCA modified marks this title alone; "" for a NUP, a .nx and data cached before.
	// MetaIdRead tells the file was read for it
	MetaId     string `json:"meta_id,omitempty"`
	MetaIdRead bool   `json:"meta_id_read,omitempty"`
}

type ContentMeta struct {
	XMLName                       xml.Name `xml:"ContentMeta"`
	Text                          string   `xml:",chardata"`
	Type                          string   `xml:"Type"`
	ID                            string   `xml:"Id"`
	Version                       int      `xml:"Version"`
	RequiredDownloadSystemVersion string   `xml:"RequiredDownloadSystemVersion"`
	Content                       []struct {
		Text          string `xml:",chardata"`
		Type          string `xml:"Type"`
		ID            string `xml:"Id"`
		Size          string `xml:"Size"`
		Hash          string `xml:"Hash"`
		KeyGeneration string `xml:"KeyGeneration"`
	} `xml:"Content"`
	Digest                string `xml:"Digest"`
	KeyGenerationMin      string `xml:"KeyGenerationMin"`
	RequiredSystemVersion string `xml:"RequiredSystemVersion"`
	OriginalId            string `xml:"OriginalId"`
}

func readBinaryCnmt(pfs0 *PFS0, data []byte) (*ContentMetaAttributes, error) {
	if pfs0 == nil || len(pfs0.Files) != 1 {
		return nil, errors.New("unexpected pfs0")
	}
	cnmtFile := pfs0.Files[0]
	if cnmtFile.StartOffset > uint64(len(data)) || cnmtFile.Size > uint64(len(data))-cnmtFile.StartOffset {
		return nil, errors.New("CNMT file is outside its container")
	}
	cnmt := data[cnmtFile.StartOffset : cnmtFile.StartOffset+cnmtFile.Size]
	if len(cnmt) < 0x20 {
		return nil, errors.New("CNMT header is truncated")
	}
	titleId := binary.LittleEndian.Uint64(cnmt[0:0x8])
	version := binary.LittleEndian.Uint32(cnmt[0x8:0xC])
	tableOffset := binary.LittleEndian.Uint16(cnmt[0xE:0x10])
	contentEntryCount := binary.LittleEndian.Uint16(cnmt[0x10:0x12])
	entriesOffset := uint64(0x20) + uint64(tableOffset)
	entriesSize := uint64(contentEntryCount) * 0x38
	if entriesOffset > uint64(len(cnmt)) || entriesSize > uint64(len(cnmt))-entriesOffset {
		return nil, errors.New("CNMT content table is truncated")
	}
	// The extended header starts at 0x20 and its size is stored at 0xE (tableOffset).
	// Offset 0x8 holds RequiredSystemVersion (base/update) or RequiredApplicationVersion (DLC).
	requiredTitleVersion := uint32(0)
	if tableOffset >= 0xC {
		requiredTitleVersion = binary.LittleEndian.Uint32(cnmt[0x28:0x2C])
	}
	//metaEntryCount := binary.LittleEndian.Uint16(cnmt[0x12:0x14])
	contents := map[string]Content{}
	for i := uint16(0); i < contentEntryCount; i++ {
		position := entriesOffset + uint64(i)*0x38
		ncaId := cnmt[position+0x20 : position+0x20+0x10]
		//fmt.Println(fmt.Sprintf("0%x", ncaId))
		contentType := ""
		switch cnmt[position+0x36 : position+0x36+1][0] {
		case 0:
			contentType = "Meta"
		case 1:
			contentType = "Program"
		case 2:
			contentType = "Data"
		case 3:
			contentType = "Control"
		case 4:
			contentType = "HtmlDocument"
		case 5:
			contentType = "LegalInformation"
		case 6:
			contentType = "DeltaFragment"
		}
		// a game of several programs (a collection) has a Program, a Control and more for each:
		// the first program keeps the plain name of its type, the others take their ID offset after
		// it ("Program#1"), so none is lost
		key := contentType
		if idOffset := cnmt[position+0x37]; idOffset != 0 {
			key = fmt.Sprintf("%s#%d", contentType, idOffset)
		}
		contents[key] = Content{ID: fmt.Sprintf("%x", ncaId)}
	}
	metaType := ""
	switch cnmt[0xC:0xD][0] {
	case ContentMetaType_Application:
		metaType = "BASE"
	case ContentMetaType_AddOnContent:
		metaType = "DLC"
	case ContentMetaType_Patch:
		metaType = "UPD"
	}

	return &ContentMetaAttributes{Contents: contents, Version: int(version), TitleId: fmt.Sprintf("%016x", titleId), Type: metaType, RequiredTitleVersion: int(requiredTitleVersion)}, nil
}

func readXmlCnmt(xmlBytes []byte) (*ContentMetaAttributes, error) {
	cmt := &ContentMeta{}
	err := xml.Unmarshal(xmlBytes, &cmt)
	if err != nil {
		return nil, err
	}
	titleId := strings.Replace(cmt.ID, "0x", "", 1)
	titleId = strings.TrimPrefix(titleId, "0X")
	if len(titleId) != 16 {
		return nil, errors.New("invalid CNMT title ID")
	}
	if _, err := hex.DecodeString(titleId); err != nil {
		return nil, errors.New("invalid CNMT title ID")
	}
	titleId = strings.ToLower(titleId)
	return &ContentMetaAttributes{Version: cmt.Version, TitleId: titleId, Type: cmt.Type}, nil
}

// cnmtEntry is a content a CNMT lists: its NCA ID and its type (6 for a delta fragment).
type cnmtEntry struct {
	id   string
	kind byte
}

// cnmtEntries gives every content a CNMT lists, in its order, or nil if it cannot be read.
func cnmtEntries(pfs0 *PFS0, data []byte) []cnmtEntry {
	if pfs0 == nil || len(pfs0.Files) != 1 {
		return nil
	}
	cnmtFile := pfs0.Files[0]
	if cnmtFile.StartOffset > uint64(len(data)) || cnmtFile.Size > uint64(len(data))-cnmtFile.StartOffset {
		return nil
	}
	cnmt := data[cnmtFile.StartOffset : cnmtFile.StartOffset+cnmtFile.Size]
	if len(cnmt) < 0x20 {
		return nil
	}
	tableOffset := binary.LittleEndian.Uint16(cnmt[0xE:0x10])
	count := binary.LittleEndian.Uint16(cnmt[0x10:0x12])
	entriesOffset := uint64(0x20) + uint64(tableOffset)
	if entriesOffset > uint64(len(cnmt)) || uint64(count)*0x38 > uint64(len(cnmt))-entriesOffset {
		return nil
	}
	entries := []cnmtEntry{}
	for i := uint64(0); i < uint64(count); i++ {
		entry := cnmt[entriesOffset+i*0x38:]
		entries = append(entries, cnmtEntry{id: fmt.Sprintf("%x", entry[0x20:0x30]), kind: entry[0x36]})
	}
	return entries
}

// cnmtDeltaFragments gives the NCA IDs of the delta fragments a CNMT lists: an update has
// them to patch an older update over the network, and installs from a file never use them.
func cnmtDeltaFragments(pfs0 *PFS0, data []byte) []string {
	ids := []string{}
	for _, entry := range cnmtEntries(pfs0, data) {
		if entry.kind == 6 {
			ids = append(ids, entry.id)
		}
	}
	return ids
}
