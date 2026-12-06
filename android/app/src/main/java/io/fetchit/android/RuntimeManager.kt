package io.fetchit.android

import android.app.ActivityManager
import android.content.Context
import android.net.ConnectivityManager
import android.os.Build
import java.io.File
import java.io.FileOutputStream

data class RuntimePaths(
    val fetchitBin: File,
    val ytdlpBin: File,
    val ffmpegBin: File,
    val ffprobeBin: File,
    val stdlibZip: File,
    val ytdlpZip: File,
    val caCertPem: File,
    val fetchitHome: File,
    val tempDir: File,
    val nativeLibDir: File
)

object RuntimeManager {
    private const val ASSET_DIR = "runtime"
    private val runtimeAssets = listOf("python-stdlib.zip", "yt-dlp.zip", "cacert.pem")

    @Synchronized
    fun ensurePrepared(context: Context): RuntimePaths {
        val nativeDir = File(context.applicationInfo.nativeLibraryDir)
        val fetchitBin = File(nativeDir, "libfetchit.so")
        val ytdlpBin = File(nativeDir, "libytdlp.so")
        val ffmpegBin = File(nativeDir, "libffmpeg.so")
        val ffprobeBin = File(nativeDir, "libffprobe.so")

        val missing = listOf(fetchitBin, ytdlpBin, ffmpegBin, ffprobeBin).filter { !it.isFile }
        if (missing.isNotEmpty()) {
            throw IllegalStateException(
                "Missing native executables in ${nativeDir.absolutePath}: ${missing.joinToString { it.name }}"
            )
        }

        val runtimeDir = File(context.filesDir, ASSET_DIR).apply { mkdirs() }
        val stampFile = File(runtimeDir, ".version_stamp")
        val expectedStamp = "${BuildConfig.VERSION_CODE}-${BuildConfig.VERSION_NAME}"
        val currentStamp = if (stampFile.isFile) stampFile.readText().trim() else ""

        val needsCopy = currentStamp != expectedStamp ||
            runtimeAssets.any { !File(runtimeDir, it).isFile }

        if (needsCopy) {
            for (assetName in runtimeAssets) {
                val outFile = File(runtimeDir, assetName)
                val tmpFile = File(runtimeDir, "$assetName.tmp")
                context.assets.open("$ASSET_DIR/$assetName").use { input ->
                    FileOutputStream(tmpFile).use { output ->
                        input.copyTo(output, bufferSize = 65536)
                    }
                }
                if (outFile.exists()) {
                    outFile.delete()
                }
                if (!tmpFile.renameTo(outFile)) {
                    throw IllegalStateException("Failed installing runtime asset: $assetName")
                }
            }
            stampFile.writeText(expectedStamp)
        }

        val fetchitHome = File(context.filesDir, "fetchit-home").apply { mkdirs() }
        val tempDir = File(context.cacheDir, "tmp").apply { mkdirs() }

        return RuntimePaths(
            fetchitBin = fetchitBin,
            ytdlpBin = ytdlpBin,
            ffmpegBin = ffmpegBin,
            ffprobeBin = ffprobeBin,
            stdlibZip = File(runtimeDir, "python-stdlib.zip"),
            ytdlpZip = File(runtimeDir, "yt-dlp.zip"),
            caCertPem = File(runtimeDir, "cacert.pem"),
            fetchitHome = fetchitHome,
            tempDir = tempDir,
            nativeLibDir = nativeDir
        )
    }

    fun buildProcessEnvironment(context: Context, paths: RuntimePaths): Map<String, String> {
        val env = LinkedHashMap<String, String>()
        env["HOME"] = context.filesDir.absolutePath
        env["FETCHIT_HOME"] = paths.fetchitHome.absolutePath
        env["TMPDIR"] = paths.tempDir.absolutePath
        env["TEMP"] = paths.tempDir.absolutePath
        env["TMP"] = paths.tempDir.absolutePath

        val existingLd = System.getenv("LD_LIBRARY_PATH")
        env["LD_LIBRARY_PATH"] = if (existingLd.isNullOrBlank()) {
            paths.nativeLibDir.absolutePath
        } else {
            "${paths.nativeLibDir.absolutePath}:$existingLd"
        }

        env["FETCHIT_YTDLP"] = paths.ytdlpBin.absolutePath
        env["FETCHIT_FFMPEG"] = paths.ffmpegBin.absolutePath
        env["FETCHIT_FFPROBE"] = paths.ffprobeBin.absolutePath
        env["FETCHIT_PY_STDLIB"] = paths.stdlibZip.absolutePath
        env["FETCHIT_YTDLP_ZIP"] = paths.ytdlpZip.absolutePath
        env["SSL_CERT_FILE"] = paths.caCertPem.absolutePath
        env["PYTHONUNBUFFERED"] = "1"
        env["GOGC"] = "40"
        env["GOMEMLIMIT"] = if (isLowMemoryDevice(context)) "32MiB" else "64MiB"

        val dns = queryActiveDnsServers(context)
        if (dns.isNotEmpty()) {
            env["FETCHIT_DNS"] = dns.joinToString(",")
        }
        return env
    }

    fun isLowMemoryDevice(context: Context): Boolean {
        val am = context.getSystemService(Context.ACTIVITY_SERVICE) as? ActivityManager ?: return false
        if (am.isLowRamDevice) return true
        val memInfo = ActivityManager.MemoryInfo()
        am.getMemoryInfo(memInfo)
        return memInfo.totalMem in 1L..1_600_000_000L
    }

    @Suppress("DEPRECATION")
    private fun queryActiveDnsServers(context: Context): List<String> {
        return try {
            val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                ?: return emptyList()
            val servers = LinkedHashSet<String>()
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
                val active = cm.activeNetwork
                val props = if (active != null) cm.getLinkProperties(active) else null
                props?.dnsServers?.mapNotNull { it.hostAddress }?.forEach { servers.add(it) }
            } else {
                for (network in cm.allNetworks) {
                    val info = cm.getNetworkInfo(network)
                    if (info != null && info.isConnected) {
                        val props = cm.getLinkProperties(network)
                        props?.dnsServers?.mapNotNull { it.hostAddress }?.forEach { servers.add(it) }
                    }
                }
            }
            servers.toList()
        } catch (_: Throwable) {
            emptyList()
        }
    }
}
