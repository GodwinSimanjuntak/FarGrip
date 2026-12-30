package com.premanhosting.fargrip;

import android.Manifest;
import android.app.Activity;
import android.app.DownloadManager;
import android.content.ActivityNotFoundException;
import android.content.ContentValues;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.media.MediaScannerConnection;
import android.net.Uri;
import android.os.Build;
import android.os.Environment;
import android.provider.MediaStore;
import android.util.Base64;
import android.webkit.MimeTypeMap;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.OutputStream;
import java.util.HashMap;
import java.util.Locale;
import java.util.Map;

/** File dari halamannya (unduhan, gambar clipboard) ke folder Download, sepotong demi sepotong. Dipanggil dari utas jembatan. */
final class Saves {
    private static final class Job { OutputStream out; Uri uri; File file; String mime; }

    private final Activity act;
    private final Map<String, Job> jobs = new HashMap<>();
    private int seq;

    Saves(Activity a) { act = a; }

    /** Android 9 ke bawah butuh izin penyimpanan. */
    boolean may() {
        return Build.VERSION.SDK_INT >= 29 || act.checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) == PackageManager.PERMISSION_GRANTED;
    }

    synchronized String begin(String name, String mime) {
        name = clean(name);
        Job j = new Job();
        j.mime = type(name, mime);
        try {
            if (Build.VERSION.SDK_INT >= 29) {
                ContentValues v = new ContentValues();
                v.put(MediaStore.Downloads.DISPLAY_NAME, name);
                v.put(MediaStore.Downloads.MIME_TYPE, j.mime);
                v.put(MediaStore.Downloads.IS_PENDING, 1);
                j.uri = act.getContentResolver().insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, v);
                if (j.uri == null) throw new IOException("MediaStore menolak");
                j.out = act.getContentResolver().openOutputStream(j.uri);
                if (j.out == null) throw new IOException("tidak bisa ditulis");
            } else {
                File dir = Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS);
                if (!dir.isDirectory() && !dir.mkdirs()) throw new IOException("folder Download tidak ada");
                j.file = free(dir, name);
                j.out = new FileOutputStream(j.file);
            }
        } catch (IOException | RuntimeException e) { // RuntimeException: penyimpanan yang menolak nama atau tidak terpasang
            Notes.add("simpan file gagal dimulai: " + e);
            drop(j);
            return "";
        }
        String id = String.valueOf(++seq);
        jobs.put(id, j);
        return id;
    }

    synchronized boolean chunk(String id, String b64) {
        Job j = jobs.get(id);
        if (j == null || j.out == null) return false;
        try { j.out.write(Base64.decode(b64, Base64.DEFAULT)); return true; } catch (IOException | IllegalArgumentException e) {
            Notes.add("simpan file terputus: " + e);
            fail(id);
            return false;
        }
    }

    synchronized boolean end(String id) {
        Job j = jobs.get(id);
        if (j == null || j.out == null) return false;
        try {
            j.out.close();
            j.out = null;
            if (j.file != null) {
                MediaScannerConnection.scanFile(act, new String[]{j.file.getPath()}, new String[]{j.mime}, (path, uri) -> { synchronized (Saves.this) { j.uri = uri; } });
            } else {
                ContentValues v = new ContentValues();
                v.put(MediaStore.Downloads.IS_PENDING, 0);
                act.getContentResolver().update(j.uri, v, null, null);
            }
            return true;
        } catch (IOException | RuntimeException e) {
            Notes.add("simpan file gagal diselesaikan: " + e);
            fail(id);
            return false;
        }
    }

    synchronized void fail(String id) {
        Job j = jobs.remove(id);
        if (j != null) drop(j);
    }

    /** Hanya file yang disimpan lewat kelas ini. */
    void view(String id) {
        Uri u;
        String mime;
        synchronized (this) {
            Job j = jobs.get(id);
            if (j == null) return;
            u = j.uri; mime = j.mime;
        }
        try {
            if (u == null) throw new ActivityNotFoundException();
            act.startActivity(new Intent(Intent.ACTION_VIEW).setDataAndType(u, mime).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION));
        } catch (RuntimeException e) { // tidak ada aplikasi untuk jenis file itu: tunjukkan foldernya
            try { act.startActivity(new Intent(DownloadManager.ACTION_VIEW_DOWNLOADS)); } catch (RuntimeException none) { Notes.add("tidak ada pembuka file"); }
        }
    }

    private void drop(Job j) {
        try { if (j.out != null) j.out.close(); } catch (IOException e) { /* memang dibuang */ }
        j.out = null;
        try {
            if (j.file != null) j.file.delete();
            else if (j.uri != null) act.getContentResolver().delete(j.uri, null, null);
        } catch (RuntimeException e) { Notes.add("sisa file tidak terhapus: " + e); }
    }

    /** Jenis dari ekstensinya, supaya bisa dibuka: Android menambah ekstensi pada nama yang tidak cocok dengan jenisnya. */
    static String type(String name, String mime) {
        int dot = name.lastIndexOf('.');
        String t = dot > 0 ? MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substring(dot + 1).toLowerCase(Locale.ROOT)) : mime;
        return t == null || !t.matches("[\\w.+-]+/[\\w.+-]+") ? "application/octet-stream" : t;
    }

    static String clean(String name) {
        name = name == null ? "" : name.replaceAll("[\\\\/:*?\"<>|\\x00-\\x1f]", "_").trim();
        while (name.startsWith(".")) name = name.substring(1);
        if (name.length() > 120) { // ekstensinya tetap
            int dot = name.lastIndexOf('.');
            String ext = dot > 0 && name.length() - dot <= 12 ? name.substring(dot) : "";
            name = name.substring(0, 120 - ext.length()) + ext;
        }
        return name.isEmpty() ? "fargrip" : name;
    }

    static File free(File dir, String name) {
        File f = new File(dir, name);
        int dot = name.lastIndexOf('.');
        String base = dot > 0 ? name.substring(0, dot) : name, ext = dot > 0 ? name.substring(dot) : "";
        for (int i = 1; f.exists(); i++) f = new File(dir, base + " (" + i + ")" + ext);
        return f;
    }
}
