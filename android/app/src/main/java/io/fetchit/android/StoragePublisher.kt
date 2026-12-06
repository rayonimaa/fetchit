package io.fetchit.android

import android.Manifest
import android.content.ContentUris
import android.content.ContentValues
import android.content.Context
import android.content.pm.PackageManager
import android.media.MediaScannerConnection
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import android.webkit.MimeTypeMap
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream

data class DownloadedItem(
    val id: String,
    val displayName: String,
    val uri: Uri,
    val sizeBytes: Long,
    val mimeType: String,
    val dateModifiedSec: Long,
    val legacyFilePath: String? = null
)

data class PublishResult(
    val published: List<DownloadedItem>,
    val destinationLabel: String
)

object StoragePublisher {
    private const val SUBDIR_NAME = "FetchIt"
    private val ignoredSuffixes = listOf(".part", ".ytdl", ".tmp", ".txt")

    fun needsLegacyWritePermission(context: Context): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.M || Build.VERSION.SDK_INT > Build.VERSION_CODES.P) {
            return false
        }
        return ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.WRITE_EXTERNAL_STORAGE
        ) != PackageManager.PERMISSION_GRANTED
    }

    fun collectOutputFiles(stagingDir: File): List<File> {
        if (!stagingDir.exists()) return emptyList()
        return stagingDir.walkTopDown()
            .filter { f ->
                f.isFile &&
                    !f.name.startsWith(".") &&
                    ignoredSuffixes.none { f.name.endsWith(it, ignoreCase = true) }
            }
            .sortedBy { it.lastModified() }
            .toList()
    }

    fun createStagingDir(context: Context): File {
        val legacyInternalStaging = File(context.filesDir, "staging")
        if (legacyInternalStaging.exists()) {
            legacyInternalStaging.deleteRecursively()
        }
        val base = if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) {
            val publicDir = getLegacyPublicDownloadsDir()
            if (ensureWritableDir(publicDir)) {
                publicDir
            } else {
                writableExternalCacheOrFiles(context)
            }
        } else {
            writableExternalCacheOrFiles(context)
        }
        cleanStaleStagingDirs(base)
        return File(base, ".staging_${System.currentTimeMillis()}").apply { mkdirs() }
    }

    fun cleanStaleStagingDirs(parentDir: File) {
        parentDir.listFiles()?.forEach { child ->
            if (child.isDirectory && child.name.startsWith(".staging_")) {
                child.deleteRecursively()
            }
        }
    }

    private fun writableExternalCacheOrFiles(context: Context): File {
        val extCache = context.externalCacheDir
        return if (extCache != null && ensureWritableDir(extCache)) extCache else context.filesDir
    }

    fun publishStagingFiles(context: Context, stagingDir: File): PublishResult {
        val files = collectOutputFiles(stagingDir)
        if (files.isEmpty()) {
            return PublishResult(emptyList(), "Downloads/$SUBDIR_NAME")
        }

        val published = ArrayList<DownloadedItem>(files.size)
        var label = "Downloads/$SUBDIR_NAME"

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            for (src in files) {
                publishViaMediaStore(context, src)?.let { published.add(it) }
            }
        } else {
            val publicDir = getLegacyPublicDownloadsDir()
            val canWritePublic = ensureWritableDir(publicDir)
            val targetDir = if (canWritePublic) {
                publicDir
            } else {
                label = "App Downloads/$SUBDIR_NAME"
                File(context.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS) ?: context.filesDir, SUBDIR_NAME)
                    .apply { mkdirs() }
            }
            val scanPaths = ArrayList<String>(files.size)
            for (src in files) {
                val dst = uniqueDestinationFile(targetDir, src.name)
                if (!src.renameTo(dst)) {
                    FileInputStream(src).use { input ->
                        FileOutputStream(dst).use { output ->
                            input.copyTo(output, bufferSize = 65536)
                        }
                    }
                    src.delete()
                }
                scanPaths.add(dst.absolutePath)
                val mime = guessMimeType(dst.name)
                val uri = FileProvider.getUriForFile(
                    context,
                    "${context.packageName}.fileprovider",
                    dst
                )
                published.add(
                    DownloadedItem(
                        id = dst.absolutePath,
                        displayName = dst.name,
                        uri = uri,
                        sizeBytes = dst.length(),
                        mimeType = mime,
                        dateModifiedSec = dst.lastModified() / 1000L,
                        legacyFilePath = dst.absolutePath
                    )
                )
            }
            if (canWritePublic && scanPaths.isNotEmpty()) {
                MediaScannerConnection.scanFile(context, scanPaths.toTypedArray(), null, null)
            }
        }

        return PublishResult(published, label)
    }

    fun listSavedDownloads(context: Context): List<DownloadedItem> {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            queryMediaStoreDownloads(context)
        } else {
            listLegacyDownloads(context)
        }
    }

    fun deleteSavedItem(context: Context, item: DownloadedItem): Boolean {
        return try {
            if (item.legacyFilePath != null) {
                val f = File(item.legacyFilePath)
                val deleted = !f.exists() || f.delete()
                if (deleted) {
                    MediaScannerConnection.scanFile(context, arrayOf(item.legacyFilePath), null, null)
                }
                deleted
            } else {
                context.contentResolver.delete(item.uri, null, null) > 0
            }
        } catch (_: Throwable) {
            false
        }
    }

    private fun publishViaMediaStore(context: Context, src: File): DownloadedItem? {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return null
        val mime = guessMimeType(src.name)
        val resolver = context.contentResolver
        val relPath = "${Environment.DIRECTORY_DOWNLOADS}/$SUBDIR_NAME"

        val values = ContentValues().apply {
            put(MediaStore.Downloads.DISPLAY_NAME, src.name)
            put(MediaStore.Downloads.MIME_TYPE, mime)
            put(MediaStore.Downloads.RELATIVE_PATH, relPath)
            put(MediaStore.Downloads.IS_PENDING, 1)
        }

        val itemUri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
            ?: return null

        return try {
            resolver.openOutputStream(itemUri)?.use { out ->
                FileInputStream(src).use { input ->
                    input.copyTo(out, bufferSize = 65536)
                }
            } ?: throw IllegalStateException("openOutputStream returned null for $itemUri")

            val doneValues = ContentValues().apply {
                put(MediaStore.Downloads.IS_PENDING, 0)
            }
            resolver.update(itemUri, doneValues, null, null)

            DownloadedItem(
                id = itemUri.toString(),
                displayName = src.name,
                uri = itemUri,
                sizeBytes = src.length(),
                mimeType = mime,
                dateModifiedSec = System.currentTimeMillis() / 1000L
            )
        } catch (t: Throwable) {
            try {
                resolver.delete(itemUri, null, null)
            } catch (_: Throwable) {
            }
            throw t
        }
    }

    private fun queryMediaStoreDownloads(context: Context): List<DownloadedItem> {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return emptyList()
        val items = ArrayList<DownloadedItem>()
        val projection = arrayOf(
            MediaStore.Downloads._ID,
            MediaStore.Downloads.DISPLAY_NAME,
            MediaStore.Downloads.SIZE,
            MediaStore.Downloads.MIME_TYPE,
            MediaStore.Downloads.DATE_MODIFIED,
            MediaStore.Downloads.RELATIVE_PATH
        )
        val selection = "${MediaStore.Downloads.RELATIVE_PATH} LIKE ? AND ${MediaStore.Downloads.IS_PENDING} = 0"
        val args = arrayOf("%$SUBDIR_NAME%")
        val sort = "${MediaStore.Downloads.DATE_MODIFIED} DESC"

        try {
            context.contentResolver.query(
                MediaStore.Downloads.EXTERNAL_CONTENT_URI,
                projection,
                selection,
                args,
                sort
            )?.use { cursor ->
                val idCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads._ID)
                val nameCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads.DISPLAY_NAME)
                val sizeCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads.SIZE)
                val mimeCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads.MIME_TYPE)
                val dateCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads.DATE_MODIFIED)

                while (cursor.moveToNext()) {
                    val id = cursor.getLong(idCol)
                    val name = cursor.getString(nameCol) ?: continue
                    val size = cursor.getLong(sizeCol)
                    val mime = cursor.getString(mimeCol)?.takeIf { it.isNotBlank() } ?: guessMimeType(name)
                    val modified = cursor.getLong(dateCol)
                    val uri = ContentUris.withAppendedId(MediaStore.Downloads.EXTERNAL_CONTENT_URI, id)
                    items.add(
                        DownloadedItem(
                            id = uri.toString(),
                            displayName = name,
                            uri = uri,
                            sizeBytes = size,
                            mimeType = mime,
                            dateModifiedSec = modified
                        )
                    )
                }
            }
        } catch (_: Throwable) {
        }
        return items
    }

    private fun listLegacyDownloads(context: Context): List<DownloadedItem> {
        val dirs = listOfNotNull(
            getLegacyPublicDownloadsDir(),
            context.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS)?.let { File(it, SUBDIR_NAME) }
        )
        val seen = HashSet<String>()
        val items = ArrayList<DownloadedItem>()
        for (dir in dirs) {
            if (!dir.isDirectory) continue
            val files = dir.listFiles()?.filter { it.isFile && !it.name.startsWith(".") } ?: continue
            for (f in files) {
                if (!seen.add(f.absolutePath)) continue
                val uri = try {
                    FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", f)
                } catch (_: Throwable) {
                    continue
                }
                items.add(
                    DownloadedItem(
                        id = f.absolutePath,
                        displayName = f.name,
                        uri = uri,
                        sizeBytes = f.length(),
                        mimeType = guessMimeType(f.name),
                        dateModifiedSec = f.lastModified() / 1000L,
                        legacyFilePath = f.absolutePath
                    )
                )
            }
        }
        return items.sortedByDescending { it.dateModifiedSec }
    }

    @Suppress("DEPRECATION")
    private fun getLegacyPublicDownloadsDir(): File {
        val base = Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS)
        return File(base, SUBDIR_NAME)
    }

    private fun ensureWritableDir(dir: File): Boolean {
        return try {
            if (!dir.exists() && !dir.mkdirs()) return false
            val probe = File(dir, ".fetchit_probe_${System.nanoTime()}")
            probe.writeText("ok")
            probe.delete()
            true
        } catch (_: Throwable) {
            false
        }
    }

    private fun uniqueDestinationFile(dir: File, filename: String): File {
        var candidate = File(dir, filename)
        if (!candidate.exists()) return candidate
        val dot = filename.lastIndexOf('.')
        val stem = if (dot > 0) filename.substring(0, dot) else filename
        val ext = if (dot > 0) filename.substring(dot) else ""
        var idx = 1
        while (candidate.exists()) {
            candidate = File(dir, "$stem ($idx)$ext")
            idx++
        }
        return candidate
    }

    fun guessMimeType(filename: String): String {
        val ext = filename.substringAfterLast('.', "").lowercase()
        return when (ext) {
            "mp4", "m4v" -> "video/mp4"
            "mkv" -> "video/x-matroska"
            "webm" -> "video/webm"
            "mov" -> "video/quicktime"
            "mp3" -> "audio/mpeg"
            "m4a", "aac" -> "audio/mp4"
            "flac" -> "audio/flac"
            "opus", "ogg" -> "audio/ogg"
            "wav" -> "audio/wav"
            else -> MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext) ?: "application/octet-stream"
        }
    }
}
