// perekam.exe: menangkap satu layar dan mengodekannya ke H.264 dengan jeda sependek mungkin. Dijalankan FarGrip (internal/media); hasilnya
// lewat stdout, perintahnya lewat stdin. Layarnya ditangkap ddagrab yang ditambal (ddagrab.patch): gambarnya dikirim begitu Windows
// selesai menggambarnya, bukan menurut jam. Lihat gerbang.h.
//
//   perekam -layar \\.\DISPLAY1 -enc h264_qsv -fps 60 -kbps 30000 -vbv 1000 [-gop N] [-ekor N] [-kursor 0|1] [-rantai FILTER] [-opsi a=1:b=2] [-uji N]
//
// stdout: satu PotonganKepala lalu isinya (H.264 Annex B, satu gambar) berulang-ulang.
// stdin, satu perintah per baris:
//   k             gambar utuh (IDR) sekarang
//   b KBPS VBV    bitrate dan jatah semburan (kbit) yang baru
//   c 0|1         kursor ikut digambar
//   q             selesai; juga bila stdin ditutup
// Kode keluar: 0 selesai, 2 tidak bisa mulai, 3 layarnya berganti (ukuran, susunan), 4 layarnya tidak bisa ditangkap lagi, 5 encodernya gagal

#define COBJMACROS
#include <windows.h>
#include <avrt.h>
#include <d3d10.h>
#include <d3d11.h>
#include <dxgi1_2.h>
#include <fcntl.h>
#include <io.h>
#include <stdio.h>
#include <string.h>
#include <timeapi.h>

#include <libavcodec/avcodec.h>
#include <libavfilter/avfilter.h>
#include <libavfilter/buffersink.h>
#include <libavutil/cpu.h>
#include <libavutil/hwcontext.h>
#include <libavutil/hwcontext_d3d11va.h>
#include <libavutil/opt.h>
#include <libavutil/pixdesc.h>

#include "perekam.h"

enum { SELESAI = 0, GAGAL_MULAI = 2, LAYAR_BERGANTI = 3, LAYAR_HILANG = 4, GAGAL_ENCODER = 5, COBA_LAGI = 100 /* tidak pernah keluar */ };

#define MULAI_LAGI 1500000 // mikrodetik: selama ini layar yang menolak ditangkap dicoba lagi

#pragma pack(push, 1)
typedef struct PotonganKepala {
    char tanda[4];     // "FGR1"
    uint32_t besar;    // byte isi sesudah kepala ini
    uint32_t sifat;    // 1 = gambar utuh, 2 = gambar baru (bukan ulangan)
    uint32_t kerja;    // mikrodetik sejak gerbangnya melepaskannya sampai selesai dikodekan
    int64_t tampil;    // QueryPerformanceCounter: Windows selesai menggambarnya, ...
    int64_t ambil;     // ... ditangkap, ...
    int64_t jadi;      // ... dan selesai dikodekan
} PotonganKepala;
#pragma pack(pop)

typedef struct Pilihan {
    const char *layar, *enc, *rantai, *opsi;
    int fps, kbps, vbv, gop, ekor, kursor, uji;
} Pilihan;

// perintah dari stdin yang dijalankan di antara dua gambar
static atomic_int minta_utuh, bitrate_baru; // bitrate_baru naik tiap kali kbps_baru dan vbv_baru diganti
static atomic_int kbps_baru, vbv_baru;

static int64_t qpc(void)
{
    LARGE_INTEGER c;
    QueryPerformanceCounter(&c);
    return c.QuadPart;
}

static int64_t mikrodetik(int64_t tik)
{
    static LARGE_INTEGER f;
    if (!f.QuadPart)
        QueryPerformanceFrequency(&f);
    return tik * 1000000 / f.QuadPart;
}

static DWORD WINAPI baca_perintah(void *p)
{
    char baris[128];
    int a, b;

    while (fgets(baris, sizeof baris, stdin)) {
        switch (baris[0]) {
        case 'k':
            atomic_store(&minta_utuh, 1);
            atomic_store(&ff_perekam.minta, 1);
            break;
        case 'b':
            if (sscanf(baris + 1, "%d %d", &a, &b) == 2 && a > 0 && b > 0) {
                atomic_store(&kbps_baru, a);
                atomic_store(&vbv_baru, b);
                atomic_fetch_add(&bitrate_baru, 1);
            }
            break;
        case 'c':
            atomic_store(&ff_perekam.kursor, atoi(baris + 1) != 0);
            break;
        case 'q':
            goto selesai;
        }
    }
selesai:
    atomic_store(&ff_perekam.henti, 1);
    Sleep(3000); // encoder yang macet tidak boleh menahan prosesnya
    ExitProcess(SELESAI);
}

// Nomor adapter dan output DXGI layar bernama nama ("\\.\DISPLAY1"). NULL = output pertama yang ada.
static int cari_layar(const char *nama, int *adapter, int *output, UINT *vendor)
{
    IDXGIFactory1 *f = NULL;
    IDXGIAdapter1 *a;
    IDXGIOutput *o;
    int ada = 0;

    if (FAILED(CreateDXGIFactory1(&IID_IDXGIFactory1, (void **)&f)))
        return 0;
    for (int i = 0; !ada && IDXGIFactory1_EnumAdapters1(f, i, &a) == S_OK; i++) {
        for (int j = 0; !ada && IDXGIAdapter1_EnumOutputs(a, j, &o) == S_OK; j++) {
            DXGI_OUTPUT_DESC d;
            DXGI_ADAPTER_DESC1 ad;
            char n[64] = "";
            if (SUCCEEDED(IDXGIOutput_GetDesc(o, &d)) && SUCCEEDED(IDXGIAdapter1_GetDesc1(a, &ad))) {
                WideCharToMultiByte(CP_UTF8, 0, d.DeviceName, -1, n, sizeof n, NULL, NULL);
                if (d.AttachedToDesktop && (!nama || !_stricmp(n, nama))) {
                    *adapter = i, *output = j, *vendor = ad.VendorId;
                    ada = 1;
                }
            }
            IDXGIOutput_Release(o);
        }
        IDXGIAdapter1_Release(a);
    }
    IDXGIFactory1_Release(f);
    return ada;
}

// Kartu grafis nomor itu, untuk ddagrab dan encodernya. Yang tidak punya bagian video, mis. PC tanpa kartu grafis dan kebanyakan VPS, tetap
// bisa menangkap layar; gambarnya lalu dikodekan CPU.
static AVBufferRef *buka_kartu(int nomor)
{
    AVBufferRef *r = NULL;
    IDXGIFactory1 *f = NULL;
    IDXGIAdapter1 *a = NULL;
    ID3D11Device *dev = NULL;
    ID3D10Multithread *mt = NULL;
    HRESULT hr = CreateDXGIFactory1(&IID_IDXGIFactory1, (void **)&f);

    if (SUCCEEDED(hr))
        hr = IDXGIFactory1_EnumAdapters1(f, nomor, &a);
    for (UINT video = D3D11_CREATE_DEVICE_VIDEO_SUPPORT; SUCCEEDED(hr) && !dev; video = 0) {
        HRESULT h = D3D11CreateDevice((IDXGIAdapter *)a, D3D_DRIVER_TYPE_UNKNOWN, NULL, D3D11_CREATE_DEVICE_BGRA_SUPPORT | video, NULL, 0,
                                      D3D11_SDK_VERSION, &dev, NULL, NULL);
        if (FAILED(h) && !video)
            hr = h;
    }
    if (dev && SUCCEEDED(ID3D11Device_QueryInterface(dev, &IID_ID3D10Multithread, (void **)&mt))) { // encodernya memakainya dari thread lain
        ID3D10Multithread_SetMultithreadProtected(mt, TRUE);
        ID3D10Multithread_Release(mt);
    }
    if (dev && (r = av_hwdevice_ctx_alloc(AV_HWDEVICE_TYPE_D3D11VA))) {
        AVD3D11VADeviceContext *h = ((AVHWDeviceContext *)r->data)->hwctx;
        h->device = dev; // miliknya sekarang
        ID3D11Device_GetImmediateContext(dev, &h->device_context);
        // ffmpeg menolak kartu tanpa bagian video, padahal menangkap dan menyalin gambar tidak memakainya. Di kartu seperti itu tempatnya diisi
        // kartunya sendiri, yang hanya akan dilepas lagi.
        if (FAILED(ID3D11Device_QueryInterface(dev, &IID_ID3D11VideoDevice, (void **)&h->video_device)))
            ID3D11Device_QueryInterface(dev, &IID_IUnknown, (void **)&h->video_device);
        if (FAILED(ID3D11DeviceContext_QueryInterface(h->device_context, &IID_ID3D11VideoContext, (void **)&h->video_context)))
            ID3D11DeviceContext_QueryInterface(h->device_context, &IID_IUnknown, (void **)&h->video_context);
        if (av_hwdevice_ctx_init(r) < 0)
            av_buffer_unref(&r);
    }
    if (a)
        IDXGIAdapter1_Release(a);
    if (f)
        IDXGIFactory1_Release(f);
    if (!r)
        fprintf(stderr, "kartu grafis %d tidak bisa dibuka (%lx)\n", nomor, (unsigned long)hr);
    return r;
}

// Encoder kartu grafis hanya bisa memakai gambar dari kartu grafisnya sendiri. Diperiksa dulu, supaya yang salah langsung ketahuan.
static int cocok(const char *enc, UINT vendor)
{
    return !strcmp(enc, "h264_qsv") ? vendor == 0x8086 : !strcmp(enc, "h264_nvenc") ? vendor == 0x10de
         : !strcmp(enc, "h264_amf") ? vendor == 0x1002 || vendor == 0x1022 : 1;
}

// Game yang memenuhi kartu grafis tidak boleh membuat perekamnya antre di belakangnya. Prioritas proses ini di kartu grafis butuh hak admin;
// tanpa itu hanya prioritas thread-nya. Tidak pernah "realtime": dengan penjadwal GPU Windows driver NVIDIA bisa macet karenanya.
static void utamakan(ID3D11Device *dev)
{
    typedef LONG(WINAPI *Atur)(HANDLE, int);
    IDXGIDevice *d = NULL;
    HRESULT hr = E_FAIL;
    LONG st = -1;
    Atur f = (Atur)(void *)GetProcAddress(GetModuleHandleW(L"gdi32.dll"), "D3DKMTSetProcessSchedulingPriorityClass");

    if (f) {
        for (int kelas = 4; kelas > 2 && (st = f(GetCurrentProcess(), kelas)) != 0; kelas--) // HIGH, ABOVE_NORMAL
            ;
    }
    if (SUCCEEDED(ID3D11Device_QueryInterface(dev, &IID_IDXGIDevice, (void **)&d))) {
        hr = IDXGIDevice_SetGPUThreadPriority(d, 7);
        IDXGIDevice_Release(d);
    }
    fprintf(stderr, "prioritas GPU: proses %s, thread %s\n", st == 0 ? "ya" : "tidak", SUCCEEDED(hr) ? "ya" : "tidak");
}

// Prosesnya tidak punya jendela, jadi Windows 11 menganggapnya pekerjaan latar: lebih pelan, dan jamnya kasar (15,6 ms).
static void jangan_dihemat(void)
{
    PROCESS_POWER_THROTTLING_STATE s = { .Version = PROCESS_POWER_THROTTLING_CURRENT_VERSION };
    s.ControlMask = PROCESS_POWER_THROTTLING_EXECUTION_SPEED | 0x4 /* IGNORE_TIMER_RESOLUTION */;
    if (!SetProcessInformation(GetCurrentProcess(), ProcessPowerThrottling, &s, sizeof s)) { // Windows 10
        s.ControlMask = PROCESS_POWER_THROTTLING_EXECUTION_SPEED;
        SetProcessInformation(GetCurrentProcess(), ProcessPowerThrottling, &s, sizeof s);
    }
    timeBeginPeriod(1);
}

static int buat_graph(const Pilihan *p, AVBufferRef *dev, int output, AVFilterGraph **graph, AVFilterContext **sink)
{
    AVFilterInOut *masuk = NULL, *keluar = NULL;
    char s[1024];
    int ret;

    snprintf(s, sizeof s, "ddagrab=gate=1:output_idx=%d:framerate=%d:draw_mouse=1%s%s[v]", output, p->fps, p->rantai ? "," : "", p->rantai ? p->rantai : "");
    if (!(*graph = avfilter_graph_alloc()))
        return AVERROR(ENOMEM);
    (*graph)->nb_threads = strncmp(p->enc, "lib", 3) ? 1 : FFMIN(av_cpu_count(), 4); // untuk CPU warnanya diubah dulu, seluruh layar
    ret = avfilter_graph_parse2(*graph, s, &masuk, &keluar);
    if (ret >= 0 && (masuk || !keluar || keluar->next))
        ret = AVERROR(EINVAL);
    for (unsigned i = 0; ret >= 0 && i < (*graph)->nb_filters; i++) {
        AVFilterContext *f = (*graph)->filters[i];
        if ((f->filter->flags & AVFILTER_FLAG_HWDEVICE) && !(f->hw_device_ctx = av_buffer_ref(dev)))
            ret = AVERROR(ENOMEM);
    }
    if (ret >= 0)
        ret = avfilter_graph_create_filter(sink, avfilter_get_by_name("buffersink"), "keluar", NULL, NULL, *graph);
    if (ret >= 0)
        ret = avfilter_link(keluar->filter_ctx, keluar->pad_idx, *sink, 0);
    if (ret >= 0)
        ret = avfilter_graph_config(*graph, NULL);
    avfilter_inout_free(&masuk);
    avfilter_inout_free(&keluar);
    return ret;
}

static void atur_bitrate(AVCodecContext *c, int kbps, int vbv)
{
    c->bit_rate = c->rc_max_rate = kbps * 1000LL;
    c->rc_buffer_size = (int)FFMIN(vbv * 1000LL, INT_MAX);
}

// Encoder dibuka dengan gambar pertamanya, dengan cara yang sama seperti program ffmpeg.
static AVCodecContext *buka_encoder(const Pilihan *p, const AVFrame *f, AVBufferRef *hw_frames)
{
    const AVCodec *codec = avcodec_find_encoder_by_name(p->enc);
    AVCodecContext *c = codec ? avcodec_alloc_context3(codec) : NULL;
    AVDictionary *opsi = NULL;
    const AVDictionaryEntry *e = NULL;
    int ret;

    if (!c) {
        fprintf(stderr, "encoder %s tidak ada\n", p->enc);
        return NULL;
    }
    c->width = f->width, c->height = f->height;
    c->pix_fmt = f->format;
    c->sample_aspect_ratio = (AVRational){ 1, 1 };
    c->color_range = f->color_range;
    c->color_primaries = f->color_primaries;
    c->color_trc = f->color_trc;
    c->colorspace = f->colorspace;
    c->chroma_sample_location = f->chroma_location;
    c->time_base = (AVRational){ 1, 1000000 };
    c->framerate = (AVRational){ p->fps, 1 };
    c->gop_size = p->gop;
    c->max_b_frames = 0;
    c->thread_count = 0;
    c->flags |= AV_CODEC_FLAG_LOW_DELAY; // tanpa ini h264_amf menahan tiap gambar sampai yang berikutnya masuk; encoder lain mengabaikannya
    atur_bitrate(c, p->kbps, p->vbv);
    if (hw_frames && !(c->hw_frames_ctx = av_buffer_ref(hw_frames)))
        goto gagal;
    if (p->opsi && (ret = av_dict_parse_string(&opsi, p->opsi, "=", ":", 0)) < 0) {
        fprintf(stderr, "opsi %s: %s\n", p->opsi, av_err2str(ret));
        goto gagal;
    }
    if ((ret = avcodec_open2(c, codec, &opsi)) < 0) {
        fprintf(stderr, "Error while opening encoder %s: %s\n", p->enc, av_err2str(ret)); // kalimat ffmpeg, yang dikenal network.TooFast
        goto gagal;
    }
    while ((e = av_dict_iterate(opsi, e)))
        fprintf(stderr, "opsi %s tidak dikenal encoder %s\n", e->key, p->enc);
    av_dict_free(&opsi);
    return c;
gagal:
    av_dict_free(&opsi);
    avcodec_free_context(&c);
    return NULL;
}

// Menyalin gambar Annex B tanpa yang tidak dipakai penerimanya: pembatas (9), keterangan (6), isian (12), dan nol di ekor yang ditambahkan
// encoder untuk memenuhi bitrate-nya (cabac_zero_words). utuh: gambar utuh tanpa SPS dan PPS mendapat yang dari extradata. Hasil = byte.
static int rapikan(const uint8_t *d, int n, uint8_t *ke, int utuh, const uint8_t *extra, int nextra)
{
    int i = 0, tulis = 0, ada_sps = 0;

    if (utuh) {
        for (int j = 0; j + 3 < n && !ada_sps; j++)
            ada_sps = !d[j] && !d[j + 1] && d[j + 2] == 1 && (d[j + 3] & 31) == 7;
        if (!ada_sps && nextra > 0)
            tulis = rapikan(extra, nextra, ke, 0, NULL, 0);
    }
    while (i + 3 <= n && (d[i] || d[i + 1] || d[i + 2] != 1))
        i++;
    while (i + 3 < n) {
        int awal = i + 3, akhir = awal, jenis;
        // awal potongan berikutnya, atau ujungnya
        for (;;) {
            const uint8_t *q = akhir < n ? memchr(d + akhir, 1, n - akhir) : NULL;
            if (!q) {
                akhir = i = n;
                break;
            }
            akhir = (int)(q - d);
            if (akhir >= awal + 2 && !d[akhir - 1] && !d[akhir - 2]) {
                akhir -= 2;
                i = akhir;
                break;
            }
            akhir++;
        }
        jenis = d[awal] & 31;
        for (;;) {
            if (akhir - awal > 3 && d[akhir - 1] == 3 && !d[akhir - 2] && !d[akhir - 3])
                akhir -= 3;
            else if (akhir > awal && !d[akhir - 1])
                akhir--;
            else
                break;
        }
        if (akhir <= awal || jenis == 6 || jenis == 9 || jenis == 12)
            continue;
        memcpy(ke + tulis, "\0\0\0\1", 4);
        memcpy(ke + tulis + 4, d + awal, akhir - awal);
        tulis += 4 + akhir - awal;
    }
    return tulis;
}

static int tulis_semua(HANDLE h, const uint8_t *d, DWORD n)
{
    while (n) {
        DWORD k = 0;
        if (!WriteFile(h, d, n, &k, NULL) || !k)
            return 0;
        d += k, n -= k;
    }
    return 1;
}

// Dari nama layarnya sampai tangkapannya siap. SELESAI = siap; COBA_LAGI = layarnya menolak tanpa sebab yang tetap.
static int siapkan(const Pilihan *p, AVFilterGraph **graph, AVFilterContext **sink, int *adapter, UINT *vendor)
{
    AVBufferRef *dev;
    int output, ret;

    if (!cari_layar(p->layar, adapter, &output, vendor)) {
        fprintf(stderr, "layar %s tidak ada\n", p->layar ? p->layar : "utama");
        return LAYAR_HILANG;
    }
    if (!cocok(p->enc, *vendor)) {
        fprintf(stderr, "layar itu di kartu grafis %04x, bukan milik %s\n", *vendor, p->enc);
        return GAGAL_MULAI;
    }
    if (!(dev = buka_kartu(*adapter)))
        return GAGAL_MULAI;
    utamakan(((AVD3D11VADeviceContext *)((AVHWDeviceContext *)dev->data)->hwctx)->device);
    ret = buat_graph(p, dev, output, graph, sink);
    av_buffer_unref(&dev); // filternya memegang sendiri
    if (ret >= 0)
        return SELESAI;
    avfilter_graph_free(graph);
    fprintf(stderr, "tangkapan layar: %s\n", av_err2str(ret));
    return ret == AVERROR(EPERM) || ret == AVERROR(EBUSY) ? LAYAR_HILANG : COBA_LAGI;
}

static int jalankan(const Pilihan *p)
{
    AVFilterGraph *graph = NULL;
    AVFilterContext *sink = NULL;
    AVCodecContext *c = NULL;
    AVFrame *f = av_frame_alloc();
    AVPacket *pkt = av_packet_alloc();
    HANDLE keluar = GetStdHandle(STD_OUTPUT_HANDLE);
    uint8_t *buf = NULL;
    size_t muat = 0;
    int64_t mulai = qpc();
    int adapter, ret, hasil, lama = 0, terkirim = 0, gpu = strncmp(p->enc, "lib", 3) != 0;
    UINT vendor;

    ff_perekam.fps = p->fps;
    atomic_store(&ff_perekam.kursor, p->kursor);
    ff_perekam.ekor = p->ekor;
    CreateThread(NULL, 0, baca_perintah, NULL, 0, NULL); // sebelum layarnya dibuka: yang sedang mati ditunggu sampai menyala
    // Layar yang sedang berganti ukuran, mis. karena sesinya baru dimulai, menolak ditangkap sebentar.
    while ((hasil = siapkan(p, &graph, &sink, &adapter, &vendor)) == COBA_LAGI) {
        if (p->uji || atomic_load(&ff_perekam.henti) || mikrodetik(qpc() - mulai) > MULAI_LAGI) {
            hasil = GAGAL_MULAI;
            break;
        }
        Sleep(100);
    }
    if (hasil != SELESAI)
        goto selesai;
    hasil = GAGAL_MULAI; // sampai encodernya terbuka
    if (gpu) { // libx264 tidak: ia bisa merebut CPU dari aplikasi di PC itu
        DWORD tugas = 0;
        HANDLE t = AvSetMmThreadCharacteristicsW(L"Capture", &tugas);
        if (t)
            AvSetMmThreadPriority(t, AVRT_PRIORITY_HIGH);
        else
            SetThreadPriority(GetCurrentThread(), THREAD_PRIORITY_HIGHEST);
    }

    while ((ret = av_buffersink_get_frame(sink, f)) >= 0) {
        int utuh, ke = atomic_load(&bitrate_baru);
        PotonganKepala *k;

        if (!c) {
            if (!(c = buka_encoder(p, f, av_buffersink_get_hw_frames_ctx(sink))))
                goto selesai;
            fprintf(stderr, "merekam %dx%d dengan %s, kartu grafis %d (%04x)\n", f->width, f->height, p->enc, adapter, vendor);
        }
        if (ke != lama) {
            lama = ke;
            atur_bitrate(c, atomic_load(&kbps_baru), atomic_load(&vbv_baru));
        }
        f->pict_type = atomic_exchange(&minta_utuh, 0) ? AV_PICTURE_TYPE_I : AV_PICTURE_TYPE_NONE;
        if (f->pict_type == AV_PICTURE_TYPE_I)
            f->flags |= AV_FRAME_FLAG_KEY;
        else
            f->flags &= ~AV_FRAME_FLAG_KEY;
        ret = avcodec_send_frame(c, f);
        av_frame_unref(f);
        if (ret < 0) {
            fprintf(stderr, "encoder: %s\n", av_err2str(ret));
            hasil = GAGAL_ENCODER;
            goto selesai;
        }
        while ((ret = avcodec_receive_packet(c, pkt)) >= 0) {
            size_t perlu = sizeof *k + pkt->size + c->extradata_size + 64 + pkt->size / 3; // awalan tiga byte menjadi empat
            if (perlu > muat) {
                muat = perlu * 2;
                if (!(buf = av_realloc_f(buf, muat, 1)))
                    goto selesai;
            }
            utuh = !!(pkt->flags & AV_PKT_FLAG_KEY);
            k = (PotonganKepala *)buf;
            *k = (PotonganKepala){ .tanda = { 'F', 'G', 'R', '1' }, .sifat = utuh | ff_perekam.baru << 1, .tampil = ff_perekam.tampil, .ambil = ff_perekam.ambil };
            k->besar = rapikan(pkt->data, pkt->size, buf + sizeof *k, utuh, c->extradata, c->extradata_size);
            k->jadi = qpc();
            k->kerja = (uint32_t)FFMIN(mikrodetik(k->jadi - ff_perekam.lepas), UINT32_MAX);
            gerbang_kerja(&ff_perekam.gerbang, k->kerja);
            if (!p->uji) // ujinya tidak menunggu ulangan sedetik sekali
                gerbang_besar(&ff_perekam.gerbang, k->besar, ff_perekam.baru);
            av_packet_unref(pkt);
            if (!k->besar)
                continue;
            if (!p->uji && !tulis_semua(keluar, buf, sizeof *k + k->besar)) { // FarGrip-nya sudah pergi
                hasil = SELESAI;
                goto selesai;
            }
            if (p->uji && ++terkirim >= p->uji) {
                hasil = SELESAI;
                goto selesai;
            }
        }
        if (ret != AVERROR(EAGAIN)) {
            fprintf(stderr, "encoder: %s\n", av_err2str(ret));
            hasil = GAGAL_ENCODER;
            goto selesai;
        }
    }
    if (ret == AVERROR_EOF) {
        hasil = SELESAI;
    } else {
        fprintf(stderr, "tangkapan layar: %s\n", av_err2str(ret));
        hasil = ret == AVERROR_OUTPUT_CHANGED ? LAYAR_BERGANTI : LAYAR_HILANG;
    }
selesai:
    fflush(stderr);
    ExitProcess(hasil); // tanpa menutup satu per satu: driver kartu grafis yang macet tidak boleh menahannya
}

int main(int argc, char **argv)
{
    Pilihan p = { .enc = "libx264", .fps = 60, .kbps = 10000, .ekor = 24 };

    for (int i = 1; i + 1 < argc; i += 2) {
        const char *n = argv[i], *v = argv[i + 1];
        if (!strcmp(n, "-layar")) p.layar = v;
        else if (!strcmp(n, "-enc")) p.enc = v;
        else if (!strcmp(n, "-rantai")) p.rantai = v;
        else if (!strcmp(n, "-opsi")) p.opsi = v;
        else if (!strcmp(n, "-fps")) p.fps = atoi(v);
        else if (!strcmp(n, "-kbps")) p.kbps = atoi(v);
        else if (!strcmp(n, "-vbv")) p.vbv = atoi(v);
        else if (!strcmp(n, "-gop")) p.gop = atoi(v);
        else if (!strcmp(n, "-ekor")) p.ekor = atoi(v);
        else if (!strcmp(n, "-kursor")) p.kursor = atoi(v);
        else if (!strcmp(n, "-uji")) p.uji = atoi(v);
        else return fprintf(stderr, "pilihan %s tidak dikenal\n", n), GAGAL_MULAI;
    }
    if (p.layar && !*p.layar)
        p.layar = NULL;
    p.fps = av_clip(p.fps, 1, 1000);
    p.kbps = FFMAX(p.kbps, 100);
    if (p.vbv <= 0)
        p.vbv = p.kbps * 2 / p.fps;
    if (p.gop <= 0)
        p.gop = FFMIN(p.fps * 300, 60000); // encoder Intel menyimpannya dalam 16 bit
    _setmode(_fileno(stdout), _O_BINARY);
    av_log_set_level(AV_LOG_ERROR);
    SetProcessDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2);
    jangan_dihemat();
    return jalankan(&p);
}
