package io.fetchit.android

data class StdoutUpdate(
    val cleanLine: String,
    val statusText: String? = null,
    val progressPercent: Int? = null,
    val failedCount: Int? = null
)

object UrlInputParser {
    private val ansiRegex = Regex("\u001B\\[[0-9;?]*[ -/]*[@-~]")
    private val urlRegex = Regex("https?://[^\\s\"'<>]+", RegexOption.IGNORE_CASE)
    private val batchStepRegex = Regex("^\\[(\\d+)/(\\d+)]\\s+(.+)$")
    private val titleRegex = Regex("^title:\\s*(.+)$")
    private val ytProgressRegex = Regex("(\\d{1,3}(?:\\.\\d+)?)%")
    private val failedSummaryRegex = Regex("(\\d+)\\s+failed\\b")

    fun extractUrls(rawText: String): List<String> {
        val seen = LinkedHashSet<String>()
        for (match in urlRegex.findAll(rawText)) {
            val cleaned = match.value.trimEnd('.', ',', ';', ')', ']')
            if (cleaned.isNotEmpty()) {
                seen.add(cleaned)
            }
        }
        if (seen.isNotEmpty()) {
            return seen.toList()
        }
        return rawText
            .split('\n', '\r', ' ', '\t')
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .distinct()
    }

    fun parseStdoutLine(rawLine: String): StdoutUpdate {
        val clean = ansiRegex.replace(rawLine, "").replace("\r", "").trimEnd()
        val trimmed = clean.trim()
        if (trimmed.isEmpty()) {
            return StdoutUpdate("")
        }

        var status: String? = null
        var pct: Int? = null
        var failed: Int? = null

        val batchMatch = batchStepRegex.find(trimmed)
        if (batchMatch != null) {
            val idx = batchMatch.groupValues[1].toIntOrNull() ?: 1
            val total = batchMatch.groupValues[2].toIntOrNull() ?: 1
            status = "[$idx/$total] ${batchMatch.groupValues[3]}"
            if (total > 1) {
                pct = (((idx - 1).coerceAtLeast(0)) * 100 / total).coerceIn(0, 99)
            }
        } else if (trimmed.startsWith("title:")) {
            val m = titleRegex.find(trimmed)
            if (m != null) {
                status = "Downloading: ${m.groupValues[1]}"
            }
        } else if (trimmed.startsWith("resolved ")) {
            status = trimmed
        } else if (trimmed.contains("→")) {
            status = "Fetching stream..."
        } else if (trimmed.contains("[download]") && trimmed.contains("%")) {
            val pm = ytProgressRegex.find(trimmed)
            val parsed = pm?.groupValues?.get(1)?.toFloatOrNull()?.toInt()
            if (parsed != null) {
                pct = parsed.coerceIn(0, 100)
                status = "Downloading ($pct%)"
            }
        } else if (trimmed.contains("[Merger]") || trimmed.contains("[ExtractAudio]")) {
            status = "Processing media with FFmpeg..."
        } else if (trimmed.contains("files ·") && trimmed.contains("MiB")) {
            val fm = failedSummaryRegex.find(trimmed)
            if (fm != null) {
                failed = fm.groupValues[1].toIntOrNull()
            }
            status = trimmed
        }

        return StdoutUpdate(
            cleanLine = clean,
            statusText = status,
            progressPercent = pct,
            failedCount = failed
        )
    }
}
