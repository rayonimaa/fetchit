package io.fetchit.android

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.view.View
import android.widget.ArrayAdapter
import android.widget.Toast
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import androidx.recyclerview.widget.LinearLayoutManager
import io.fetchit.android.databinding.ActivityMainBinding
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

class MainActivity : AppCompatActivity() {

    private lateinit var binding: ActivityMainBinding
    private lateinit var filesAdapter: DownloadedFilesAdapter

    private val videoFormats = listOf("mp4", "mkv", "webm", "mov", "original")
    private val audioFormats = listOf("mp3", "m4a", "flac", "opus", "wav", "aac", "original")
    private val videoQualities = listOf("best", "4k", "2k", "1080p", "720p", "480p", "360p")
    private val audioQualities = listOf("best", "320k", "256k", "192k", "128k")

    private var isVideoMode = true
    private var pendingStartAfterPerm: (() -> Unit)? = null

    private val permLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions()
    ) {
        val action = pendingStartAfterPerm
        pendingStartAfterPerm = null
        action?.invoke()
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        binding = ActivityMainBinding.inflate(layoutInflater)
        setContentView(binding.root)

        binding.toolbar.subtitle = "v${BuildConfig.VERSION_NAME}"
        setupControls()
        setupFilesList()
        observeState()
        handleIncomingIntent(intent)
        refreshSavedDownloads()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleIncomingIntent(intent)
    }

    private fun setupControls() {
        applyMediaMode(video = true)

        binding.toggleMediaType.addOnButtonCheckedListener { _, checkedId, isChecked ->
            if (!isChecked) return@addOnButtonCheckedListener
            applyMediaMode(video = checkedId == R.id.btnModeVideo)
        }

        binding.actFormat.setOnItemClickListener { _, _, _, _ ->
            updateQualityAvailability()
        }

        binding.btnPaste.setOnClickListener {
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
            val clipText = cm.primaryClip?.getItemAt(0)?.coerceToText(this)?.toString().orEmpty().trim()
            if (clipText.isEmpty()) {
                toast("Clipboard is empty")
                return@setOnClickListener
            }
            val extracted = UrlInputParser.extractUrls(clipText)
            appendUrlsToField(extracted)
        }

        binding.btnClear.setOnClickListener {
            binding.etUrls.setText("")
        }

        binding.btnDownload.setOnClickListener {
            triggerDownload()
        }

        binding.btnStop.setOnClickListener {
            DownloadService.stopDownload(this)
        }

        binding.btnCopyLogs.setOnClickListener {
            val text = binding.tvLogs.text?.toString().orEmpty()
            if (text.isBlank()) return@setOnClickListener
            val cm = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
            cm.setPrimaryClip(ClipData.newPlainText("FetchIt Logs", text))
            toast("Logs copied")
        }

        binding.btnRefreshFiles.setOnClickListener {
            refreshSavedDownloads()
        }
    }

    private fun setupFilesList() {
        filesAdapter = DownloadedFilesAdapter(
            onOpen = { item -> openDownloadedItem(item) },
            onShare = { item -> shareDownloadedItem(item) },
            onDelete = { item ->
                lifecycleScope.launch(Dispatchers.IO) {
                    val ok = StoragePublisher.deleteSavedItem(applicationContext, item)
                    val refreshed = StoragePublisher.listSavedDownloads(applicationContext)
                    withContext(Dispatchers.Main) {
                        DownloadRepository.updateSavedItems(refreshed)
                        toast(if (ok) "Deleted ${item.displayName}" else "Could not delete file")
                    }
                }
            }
        )
        binding.rvSavedFiles.apply {
            layoutManager = LinearLayoutManager(this@MainActivity)
            adapter = filesAdapter
        }
    }

    private fun observeState() {
        lifecycleScope.launch {
            DownloadRepository.state.collect { state ->
                binding.btnDownload.isEnabled = !state.isRunning
                binding.btnStop.isEnabled = state.isRunning
                binding.tvStatus.text = state.statusText

                if (state.isRunning) {
                    if (state.progressPercent != null) {
                        binding.progressBar.visibility = View.VISIBLE
                        binding.progressBar.setProgressCompat(state.progressPercent, true)
                    } else {
                        if (!binding.progressBar.isIndeterminate) {
                            binding.progressBar.visibility = View.GONE
                            binding.progressBar.isIndeterminate = true
                        }
                        binding.progressBar.visibility = View.VISIBLE
                    }
                } else if (state.progressPercent != null) {
                    binding.progressBar.visibility = View.VISIBLE
                    binding.progressBar.isIndeterminate = false
                    binding.progressBar.progress = state.progressPercent
                } else {
                    binding.progressBar.visibility = View.GONE
                }

                binding.tvLogs.text = state.logs.joinToString("\n")
                binding.logScroll.post {
                    binding.logScroll.fullScroll(View.FOCUS_DOWN)
                }

                filesAdapter.submitList(state.savedItems)
                binding.tvEmptyFiles.visibility = if (state.savedItems.isEmpty()) View.VISIBLE else View.GONE
            }
        }
    }

    private fun applyMediaMode(video: Boolean) {
        isVideoMode = video
        val formats = if (video) videoFormats else audioFormats
        val qualities = if (video) videoQualities else audioQualities
        binding.actFormat.setAdapter(ArrayAdapter(this, android.R.layout.simple_list_item_1, formats))
        binding.actFormat.setText(formats.first(), false)
        binding.actQuality.setAdapter(ArrayAdapter(this, android.R.layout.simple_list_item_1, qualities))
        binding.actQuality.setText(qualities.first(), false)
        updateQualityAvailability()
    }

    private fun updateQualityAvailability() {
        val fmt = binding.actFormat.text?.toString()?.trim().orEmpty()
        val disableQuality = fmt == "original" || fmt == "flac" || fmt == "wav"
        binding.tilQuality.isEnabled = !disableQuality
        binding.actQuality.isEnabled = !disableQuality
    }

    private fun handleIncomingIntent(intent: Intent?) {
        if (intent?.action != Intent.ACTION_SEND) return
        val shared = intent.getStringExtra(Intent.EXTRA_TEXT).orEmpty().trim()
        if (shared.isEmpty()) return
        val urls = UrlInputParser.extractUrls(shared)
        if (urls.isNotEmpty()) {
            appendUrlsToField(urls)
        }
    }

    private fun appendUrlsToField(urls: List<String>) {
        val current = UrlInputParser.extractUrls(binding.etUrls.text?.toString().orEmpty())
        val merged = (current + urls).distinct()
        binding.etUrls.setText(merged.joinToString("\n"))
        binding.etUrls.setSelection(binding.etUrls.text?.length ?: 0)
    }

    private fun triggerDownload() {
        val raw = binding.etUrls.text?.toString().orEmpty()
        val urls = UrlInputParser.extractUrls(raw)
        if (urls.isEmpty()) {
            toast("Enter at least one valid URL")
            return
        }

        val rawFmt = binding.actFormat.text?.toString()?.trim().orEmpty()
        val cliFormat = when {
            rawFmt == "original" && isVideoMode -> "bestvideo+bestaudio/best"
            rawFmt == "original" && !isVideoMode -> "bestaudio/best"
            rawFmt.isNotEmpty() -> rawFmt
            isVideoMode -> "mp4"
            else -> "mp3"
        }
        val quality = binding.actQuality.text?.toString()?.trim().orEmpty().ifBlank { "best" }

        val missingPerms = ArrayList<String>()
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            missingPerms.add(Manifest.permission.POST_NOTIFICATIONS)
        }
        if (StoragePublisher.needsLegacyWritePermission(this)) {
            missingPerms.add(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        }

        val startAction = {
            DownloadService.startDownload(this, ArrayList(urls), cliFormat, quality)
        }

        if (missingPerms.isNotEmpty()) {
            pendingStartAfterPerm = startAction
            permLauncher.launch(missingPerms.toTypedArray())
        } else {
            startAction()
        }
    }

    private fun refreshSavedDownloads() {
        lifecycleScope.launch(Dispatchers.IO) {
            val items = StoragePublisher.listSavedDownloads(applicationContext)
            withContext(Dispatchers.Main) {
                DownloadRepository.updateSavedItems(items)
            }
        }
    }

    private fun openDownloadedItem(item: DownloadedItem) {
        val viewIntent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(item.uri, item.mimeType)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        try {
            startActivity(Intent.createChooser(viewIntent, item.displayName))
        } catch (_: Throwable) {
            val fallback = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(item.uri, "*/*")
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }
            try {
                startActivity(Intent.createChooser(fallback, item.displayName))
            } catch (_: Throwable) {
                toast("No app installed to open ${item.displayName}")
            }
        }
    }

    private fun shareDownloadedItem(item: DownloadedItem) {
        val shareIntent = Intent(Intent.ACTION_SEND).apply {
            type = item.mimeType
            putExtra(Intent.EXTRA_STREAM, item.uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        startActivity(Intent.createChooser(shareIntent, "Share ${item.displayName}"))
    }

    private fun toast(msg: String) {
        Toast.makeText(this, msg, Toast.LENGTH_SHORT).show()
    }
}
