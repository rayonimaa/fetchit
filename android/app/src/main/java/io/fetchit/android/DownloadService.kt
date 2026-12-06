package io.fetchit.android

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import androidx.core.app.NotificationCompat
import androidx.core.app.ServiceCompat
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.concurrent.thread

class DownloadService : Service() {
    companion object {
        const val ACTION_START = "io.fetchit.android.action.START"
        const val ACTION_STOP = "io.fetchit.android.action.STOP"
        const val EXTRA_URLS = "urls"
        const val EXTRA_FORMAT = "format"
        const val EXTRA_QUALITY = "quality"

        private const val CHANNEL_ID = "fetchit_downloads"
        private const val NOTIF_ID = 1001

        fun startDownload(context: Context, urls: ArrayList<String>, format: String, quality: String) {
            val intent = Intent(context, DownloadService::class.java).apply {
                action = ACTION_START
                putStringArrayListExtra(EXTRA_URLS, urls)
                putExtra(EXTRA_FORMAT, format)
                putExtra(EXTRA_QUALITY, quality)
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
        }

        fun stopDownload(context: Context) {
            val intent = Intent(context, DownloadService::class.java).apply {
                action = ACTION_STOP
            }
            context.startService(intent)
        }
    }

    @Volatile
    private var activeProcess: Process? = null
    private val cancelRequested = AtomicBoolean(false)
    private val running = AtomicBoolean(false)

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        ensureNotificationChannel()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                cancelRequested.set(true)
                DownloadRepository.appendLog("[fetchit] Cancelling download...", status = "Stopping...")
                activeProcess?.let { proc ->
                    thread(name = "fetchit-stop") {
                        try {
                            proc.destroy()
                            Thread.sleep(800)
                            val stillAlive = try {
                                proc.exitValue()
                                false
                            } catch (_: IllegalThreadStateException) {
                                true
                            }
                            if (stillAlive && Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                                proc.destroyForcibly()
                            }
                        } catch (_: Throwable) {
                        }
                    }
                }
                if (!running.get()) {
                    stopSelf()
                }
                return START_NOT_STICKY
            }

            ACTION_START -> {
                val urls = intent.getStringArrayListExtra(EXTRA_URLS)?.filter { it.isNotBlank() }.orEmpty()
                val format = intent.getStringExtra(EXTRA_FORMAT).orEmpty().ifBlank { "mp4" }
                val quality = intent.getStringExtra(EXTRA_QUALITY).orEmpty().ifBlank { "best" }
                if (urls.isEmpty()) {
                    stopSelf()
                    return START_NOT_STICKY
                }
                if (!running.compareAndSet(false, true)) {
                    DownloadRepository.appendLog("[fetchit] A download is already running.")
                    return START_NOT_STICKY
                }

                cancelRequested.set(false)
                val notif = buildNotification("Starting download...", indeterminate = true, ongoing = true)
                ServiceCompat.startForeground(
                    this,
                    NOTIF_ID,
                    notif,
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                        ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
                    } else {
                        0
                    }
                )
                DownloadRepository.beginJob("Preparing runtime...")
                runDownloadJob(urls, format, quality)
            }
        }
        return START_NOT_STICKY
    }

    private fun runDownloadJob(urls: List<String>, format: String, quality: String) {
        thread(name = "fetchit-worker") {
            val pm = getSystemService(Context.POWER_SERVICE) as? PowerManager
            val wakeLock = pm?.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "fetchit:download")?.apply {
                setReferenceCounted(false)
                acquire(30 * 60 * 1000L)
            }
            val stagingDir = StoragePublisher.createStagingDir(applicationContext)

            try {
                val runtimePaths = RuntimeManager.ensurePrepared(applicationContext)
                val envMap = RuntimeManager.buildProcessEnvironment(applicationContext, runtimePaths)
                val connections = if (RuntimeManager.isLowMemoryDevice(applicationContext)) "2" else "4"

                val args = ArrayList<String>().apply {
                    add(runtimePaths.fetchitBin.absolutePath)
                    add("-y")
                    add("-V")
                    add("-x")
                    add(connections)
                    add("-f")
                    add(format)
                    if (quality.isNotBlank() &&
                        !format.equals("bestvideo+bestaudio/best", ignoreCase = true) &&
                        !format.equals("bestaudio/best", ignoreCase = true) &&
                        !format.equals("flac", ignoreCase = true) &&
                        !format.equals("wav", ignoreCase = true)
                    ) {
                        add("-q")
                        add(quality)
                    }
                    add("-o")
                    add(stagingDir.absolutePath)
                    addAll(urls)
                }

                DownloadRepository.appendLog(
                    "[fetchit] Starting ${urls.size} URL(s) -> format=$format quality=$quality",
                    status = "Resolving media..."
                )
                updateNotification("Downloading (${urls.size} item(s))...", indeterminate = true, ongoing = true)

                val pb = ProcessBuilder(args).apply {
                    directory(stagingDir)
                    redirectErrorStream(true)
                    environment().putAll(envMap)
                }

                val process = pb.start()
                activeProcess = process

                var reportedFailures = 0
                BufferedReader(InputStreamReader(process.inputStream)).use { reader ->
                    while (true) {
                        val line = reader.readLine() ?: break
                        val update = UrlInputParser.parseStdoutLine(line)
                        if (update.failedCount != null) {
                            reportedFailures = update.failedCount
                        }
                        if (update.cleanLine.isNotEmpty() || update.statusText != null || update.progressPercent != null) {
                            DownloadRepository.appendLog(
                                update.cleanLine,
                                status = update.statusText,
                                progressPercent = update.progressPercent
                            )
                            if (update.progressPercent != null || update.statusText != null) {
                                updateNotification(
                                    update.statusText ?: "Downloading...",
                                    indeterminate = update.progressPercent == null,
                                    progress = update.progressPercent ?: 0,
                                    ongoing = true
                                )
                            }
                        }
                    }
                }

                val exitCode = process.waitFor()
                activeProcess = null

                if (cancelRequested.get()) {
                    DownloadRepository.finishJob("Cancelled", error = "Download cancelled")
                    updateNotification("Download cancelled", indeterminate = false, ongoing = false)
                    return@thread
                }

                val producedFiles = StoragePublisher.collectOutputFiles(stagingDir)
                if (producedFiles.isEmpty() || exitCode != 0 || (reportedFailures > 0 && producedFiles.isEmpty())) {
                    val errMsg = when {
                        exitCode != 0 -> "fetchit exited with code $exitCode"
                        reportedFailures > 0 -> "$reportedFailures URL(s) failed"
                        else -> "No output media file produced"
                    }
                    DownloadRepository.appendLog("[fetchit] Error: $errMsg")
                    DownloadRepository.finishJob("Failed: $errMsg", error = errMsg)
                    updateNotification("Download failed", indeterminate = false, ongoing = false)
                    return@thread
                }

                DownloadRepository.appendLog(
                    "[fetchit] Saving ${producedFiles.size} file(s) to Downloads...",
                    status = "Saving to Downloads/FetchIt..."
                )
                val pub = StoragePublisher.publishStagingFiles(applicationContext, stagingDir)
                val savedItems = StoragePublisher.listSavedDownloads(applicationContext)
                DownloadRepository.updateSavedItems(savedItems)

                val summary = if (reportedFailures > 0) {
                    "Saved ${pub.published.size} file(s) (${reportedFailures} failed) in ${pub.destinationLabel}"
                } else {
                    "Saved ${pub.published.size} file(s) to ${pub.destinationLabel}"
                }
                DownloadRepository.appendLog("[fetchit] $summary")
                DownloadRepository.finishJob(
                    summary,
                    error = if (reportedFailures > 0) "$reportedFailures item(s) failed" else null,
                    progressPercent = 100
                )
                updateNotification(summary, indeterminate = false, progress = 100, ongoing = false)
            } catch (t: Throwable) {
                val msg = t.message ?: t.javaClass.simpleName
                DownloadRepository.appendLog("[fetchit] Error: $msg")
                DownloadRepository.finishJob("Failed: $msg", error = msg)
                updateNotification("Download failed", indeterminate = false, ongoing = false)
            } finally {
                activeProcess = null
                stagingDir.deleteRecursively()
                try {
                    if (wakeLock?.isHeld == true) wakeLock.release()
                } catch (_: Throwable) {
                }
                running.set(false)
                ServiceCompat.stopForeground(this@DownloadService, ServiceCompat.STOP_FOREGROUND_DETACH)
                stopSelf()
            }
        }
    }

    private fun ensureNotificationChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
            val channel = NotificationChannel(
                CHANNEL_ID,
                getString(R.string.notification_channel_name),
                NotificationManager.IMPORTANCE_LOW
            ).apply {
                description = getString(R.string.notification_channel_desc)
            }
            nm.createNotificationChannel(channel)
        }
    }

    private fun updateNotification(
        text: String,
        indeterminate: Boolean,
        progress: Int = 0,
        ongoing: Boolean
    ) {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.notify(NOTIF_ID, buildNotification(text, indeterminate, progress, ongoing))
    }

    private fun buildNotification(
        text: String,
        indeterminate: Boolean,
        progress: Int = 0,
        ongoing: Boolean
    ): Notification {
        val immFlag = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) PendingIntent.FLAG_IMMUTABLE else 0
        val openAppIntent = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_UPDATE_CURRENT or immFlag
        )
        val builder = NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentTitle(getString(R.string.app_name))
            .setContentText(text)
            .setContentIntent(openAppIntent)
            .setOnlyAlertOnce(true)
            .setOngoing(ongoing)

        if (ongoing) {
            builder.setSmallIcon(android.R.drawable.stat_sys_download)
            builder.setProgress(100, progress, indeterminate)
            val stopPending = PendingIntent.getService(
                this,
                1,
                Intent(this, DownloadService::class.java).apply { action = ACTION_STOP },
                PendingIntent.FLAG_UPDATE_CURRENT or immFlag
            )
            builder.addAction(android.R.drawable.ic_menu_close_clear_cancel, getString(R.string.stop_download), stopPending)
        } else {
            builder.setAutoCancel(true)
        }
        return builder.build()
    }
}
