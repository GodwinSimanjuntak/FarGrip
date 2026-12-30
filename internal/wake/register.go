package wake

import (
	"fargrip/internal/proto"
)

// GuardRegister = pendaftaran penjaga yang bukan PC di /ws/host. Hub menjawab "registered" dengan Wol = WolGuard, atau
// AcctRevoked dengan alasannya (wakerRemoved / WakerAgain) bila kredensialnya tidak berlaku. Hub versi lama menjawab
// "error" bad-register, karena tidak ada ID.
func GuardRegister(cred string, c WolConf) proto.Msg {
	return proto.Msg{T: "register", Token: cred, Wol: proto.WolGuard, Nets: c.Tags(), Delay: WolMaxDelay}
}

// PairRep = jawaban /api/account/pair.
type PairRep struct {
	Code    string `json:"code"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Minutes int    `json:"minutes"`
	Error   string `json:"error"`
}

// PairLink = tautan untuk memasangkan. Paruh kunci hanya ikut di tautan penjaga.
func PairLink(hub string, p PairRep, ring WakeRing) string {
	link := hub + "/bangun#" + p.Code
	if p.Kind == proto.WakerGuard {
		for _, k := range ring {
			link += "." + k.Half()
		}
	}
	return link
}
