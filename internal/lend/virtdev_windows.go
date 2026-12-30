package lend

import (
	"runtime"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
)

// ListAudioEnds = perangkat suara PC ini yang aktif, untuk AudioCables. Hanya membaca daftarnya; tidak ada yang dibuka atau direkam.
func ListAudioEnds() (list []AudioEnd, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if e := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); e != nil {
		if oe, ok := e.(*ole.OleError); !ok || oe.Code() != 1 { // S_FALSE = sudah init
			return nil, e
		}
	}
	defer ole.CoUninitialize()
	var mmde *wca.IMMDeviceEnumerator
	if err = wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
		return nil, err
	}
	defer mmde.Release()
	for _, flow := range []uint32{wca.ERender, wca.ECapture} {
		var d *wca.IMMDevice
		def := map[uint32]string{} // peran -> ID perangkat bawaannya
		for _, role := range []uint32{wca.EConsole, wca.ECommunications} {
			id := ""
			if mmde.GetDefaultAudioEndpoint(flow, role, &d) == nil {
				d.GetId(&id)
				d.Release()
			}
			def[role] = id
		}
		var all *wca.IMMDeviceCollection
		if err = mmde.EnumAudioEndpoints(flow, wca.DEVICE_STATE_ACTIVE, &all); err != nil {
			return nil, err
		}
		var n uint32
		err = all.GetCount(&n)
		for i := uint32(0); err == nil && i < n; i++ {
			if all.Item(i, &d) != nil { // dicabut selagi dibaca
				continue
			}
			e := AudioEnd{Out: flow == wca.ERender}
			if d.GetId(&e.ID) == nil {
				e.Name, e.Driver = endName(d)
				e.Default, e.Calls = e.ID == def[wca.EConsole], e.ID == def[wca.ECommunications]
				list = append(list, e)
			}
			d.Release()
		}
		all.Release()
		if err != nil {
			return nil, err
		}
	}
	return list, nil
}

const vtLPWSTR = 31 // jenis PROPVARIANT: teks UTF-16

func endName(d *wca.IMMDevice) (name, driver string) {
	var ps *wca.IPropertyStore
	if d.OpenPropertyStore(wca.STGM_READ, &ps) != nil {
		return "", ""
	}
	defer ps.Release()
	read := func(key *wca.PROPERTYKEY) string {
		var v wca.PROPVARIANT
		if ps.GetValue(key, &v) != nil || v.VT != vtLPWSTR || v.Val == 0 { // tidak ada: jenisnya kosong, dan String membaca alamat nol
			return ""
		}
		return v.String()
	}
	return read(&wca.PKEY_Device_FriendlyName), read(&wca.PKEY_DeviceInterface_FriendlyName)
}
