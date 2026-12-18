package firmware

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
)

//go:embed catalog.v1.json
var catalogJSON string

var deviceCatalog = loadCatalog()

type catalog struct {
	switches       map[identity]string
	openWrtRelease string
	frontPanels    map[panelModel]FrontPanelLayout
}

type releaseEvidence struct {
	Version   string `json:"version"`
	Source    string `json:"source"`
	CheckedOn string `json:"checked_on"`
}

func (r releaseEvidence) validate() error {
	if strings.TrimSpace(r.Version) == "" {
		return errors.New("missing release version")
	}
	source, err := url.Parse(r.Source)
	if err != nil || source.Scheme != "https" || source.Hostname() == "" || source.User != nil {
		return errors.New("release source must be an HTTPS URL without credentials")
	}
	if _, err := time.Parse(time.DateOnly, r.CheckedOn); err != nil {
		return errors.New("release verification date must be YYYY-MM-DD")
	}
	return nil
}

func loadCatalog() catalog {
	c, err := decodeCatalog(catalogJSON)
	if err != nil {
		panic(fmt.Errorf("embedded device catalog: %w", err))
	}
	return c
}

func decodeCatalog(data string) (catalog, error) {
	var doc struct {
		SchemaVersion int               `json:"schema_version"`
		OpenWrt       releaseEvidence   `json:"openwrt"`
		FrontPanels   []frontPanelEntry `json:"front_panels"`
		Switches      []struct {
			Vendor            string           `json:"vendor"`
			Model             string           `json:"model"`
			Hardware          string           `json:"hardware"`
			QualifiedFirmware string           `json:"qualified_firmware"`
			VendorRelease     *releaseEvidence `json:"latest_vendor_release"`
		} `json:"switches"`
	}
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return catalog{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return catalog{}, errors.New("trailing data in firmware catalog")
	}
	if doc.SchemaVersion != 1 {
		return catalog{}, fmt.Errorf("unsupported firmware catalog schema version %d", doc.SchemaVersion)
	}
	if err := doc.OpenWrt.validate(); err != nil {
		return catalog{}, fmt.Errorf("OpenWrt: %w", err)
	}
	if versionParts(openWrtVersion, doc.OpenWrt.Version) == nil {
		return catalog{}, errors.New("OpenWrt version must be a stable release")
	}
	if len(doc.Switches) == 0 {
		return catalog{}, errors.New("no switch entries in firmware catalog")
	}

	panels, err := indexFrontPanels(doc.FrontPanels)
	if err != nil {
		return catalog{}, err
	}
	c := catalog{
		switches: make(map[identity]string, len(doc.Switches)), openWrtRelease: doc.OpenWrt.Version,
		frontPanels: panels,
	}
	for i, entry := range doc.Switches {
		if strings.TrimSpace(entry.Vendor) == "" || strings.TrimSpace(entry.Model) == "" || strings.TrimSpace(entry.Hardware) == "" {
			return catalog{}, fmt.Errorf("switch entry %d requires a vendor, model and hardware revision", i+1)
		}
		key := identity{entry.Vendor, entry.Model, entry.Hardware}
		if _, exists := c.switches[key]; exists {
			return catalog{}, fmt.Errorf("duplicate switch entry for %s %s hardware %s", entry.Vendor, entry.Model, entry.Hardware)
		}
		if entry.VendorRelease != nil {
			if err := entry.VendorRelease.validate(); err != nil {
				return catalog{}, fmt.Errorf("switch entry %d: %w", i+1, err)
			}
		}
		if entry.QualifiedFirmware == "" && entry.VendorRelease == nil {
			return catalog{}, fmt.Errorf("switch entry %d requires a qualified firmware or vendor release", i+1)
		}
		c.switches[key] = entry.QualifiedFirmware
	}
	return c, nil
}
