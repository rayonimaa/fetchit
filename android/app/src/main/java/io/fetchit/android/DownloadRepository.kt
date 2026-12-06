package io.fetchit.android

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update

data class DownloadUiState(
    val isRunning: Boolean = false,
    val statusText: String = "Ready",
    val progressPercent: Int? = null,
    val logs: List<String> = emptyList(),
    val savedItems: List<DownloadedItem> = emptyList(),
    val lastError: String? = null
)

object DownloadRepository {
    private const val MAX_LOG_LINES = 500
    private val _state = MutableStateFlow(DownloadUiState())
    val state: StateFlow<DownloadUiState> = _state.asStateFlow()

    fun beginJob(status: String) {
        _state.update {
            it.copy(
                isRunning = true,
                statusText = status,
                progressPercent = null,
                logs = emptyList(),
                lastError = null
            )
        }
    }

    fun appendLog(line: String, status: String? = null, progressPercent: Int? = null) {
        if (line.isBlank() && status == null && progressPercent == null) return
        _state.update { cur ->
            val updatedLogs = if (line.isBlank()) {
                cur.logs
            } else {
                val next = cur.logs + line
                if (next.size > MAX_LOG_LINES) next.takeLast(MAX_LOG_LINES) else next
            }
            cur.copy(
                logs = updatedLogs,
                statusText = status ?: cur.statusText,
                progressPercent = progressPercent ?: cur.progressPercent
            )
        }
    }

    fun finishJob(status: String, error: String? = null, progressPercent: Int? = null) {
        _state.update {
            it.copy(
                isRunning = false,
                statusText = status,
                progressPercent = progressPercent,
                lastError = error
            )
        }
    }

    fun updateSavedItems(items: List<DownloadedItem>) {
        _state.update { it.copy(savedItems = items) }
    }
}
