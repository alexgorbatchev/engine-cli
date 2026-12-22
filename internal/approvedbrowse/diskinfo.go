package approvedbrowse

import "encoding/xml"

// removableDisk interprets the metadata for an exact macOS disk and mount point.
func removableDisk(info []byte, path, device string) bool {
	var plist struct {
		XMLName xml.Name `xml:"plist"`
		Dict    struct {
			Fields []struct {
				XMLName xml.Name
				Text    string `xml:",chardata"`
			} `xml:",any"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal(info, &plist); err != nil || len(plist.Dict.Fields)%2 != 0 {
		return false
	}
	value := map[string]string{}
	for i := 0; i < len(plist.Dict.Fields); i += 2 {
		key, field := plist.Dict.Fields[i], plist.Dict.Fields[i+1]
		if key.XMLName.Local != "key" {
			return false
		}
		value[key.Text] = field.Text
		if field.XMLName.Local == "true" || field.XMLName.Local == "false" {
			value[key.Text] = field.XMLName.Local
		}
	}
	if value["MountPoint"] != path || value["DeviceNode"] != device || value["Internal"] != "false" ||
		value["VirtualOrPhysical"] == "Virtual" {
		return false
	}
	switch value["BusProtocol"] {
	case "USB", "Secure Digital", "Thunderbolt", "FireWire":
		return true
	}
	return value["VirtualOrPhysical"] == "Physical" && value["RemovableMedia"] == "true"
}
