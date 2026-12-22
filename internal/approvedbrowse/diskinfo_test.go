package approvedbrowse

import (
	"strings"
	"testing"
)

func TestBrowseMacOSRemovableDisk(t *testing.T) {
	const info = `<plist version="1.0"><dict>
		<key>MountPoint</key><string>/Volumes/Music</string>
		<key>DeviceNode</key><string>/dev/disk4s1</string>
		<key>Internal</key><false/>
		<key>VirtualOrPhysical</key><string>Physical</string>
		<key>BusProtocol</key><string>USB</string>
		<key>RemovableMedia</key><false/>
		<key>VolumeName</key><string>Music</string>
	</dict></plist>`
	if !removableDisk([]byte(info), "/Volumes/Music", "/dev/disk4s1") {
		t.Fatal("external USB disk rejected")
	}
	for _, test := range []struct{ from, to string }{
		{"/Volumes/Music", "/Volumes/Other"},
		{"/dev/disk4s1", "/dev/disk5s1"},
		{"<key>Internal</key><false/>", "<key>Internal</key><true/>"},
		{">Physical<", ">Virtual<"},
		{">USB<", ">Disk Image<"},
		{"</plist>", ""},
	} {
		changed := strings.Replace(info, test.from, test.to, 1)
		if removableDisk([]byte(changed), "/Volumes/Music", "/dev/disk4s1") {
			t.Fatalf("disk accepted after replacing %q with %q", test.from, test.to)
		}
	}
}
