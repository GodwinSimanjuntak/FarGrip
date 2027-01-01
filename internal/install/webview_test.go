package install

import (
	"net/url"
	"testing"
)

func TestFromMicrosoft(t *testing.T) {
	for in, want := range map[string]bool{
		webviewURL: true, "https://msedge.sf.dl.delivery.mp.microsoft.com/filestreamingservice/files/x/MicrosoftEdgeWebview2Setup.exe": true, "https://MICROSOFT.com:443/a": true,
		"http://go.microsoft.com/a": false, "https://go.microsoft.com.contoh.id/a": false, "https://bukanmicrosoft.com/a": false, "https://contoh.id/?u=https://go.microsoft.com": false,
	} {
		if u, err := url.Parse(in); err != nil || fromMicrosoft(u) != want {
			t.Errorf("%s: %v, seharusnya %v (%v)", in, !want, want, err)
		}
	}
}
