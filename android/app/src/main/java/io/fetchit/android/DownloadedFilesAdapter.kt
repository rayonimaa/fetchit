package io.fetchit.android

import android.text.format.Formatter
import android.view.LayoutInflater
import android.view.ViewGroup
import androidx.recyclerview.widget.RecyclerView
import io.fetchit.android.databinding.ItemDownloadedFileBinding
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

class DownloadedFilesAdapter(
    private val onOpen: (DownloadedItem) -> Unit,
    private val onShare: (DownloadedItem) -> Unit,
    private val onDelete: (DownloadedItem) -> Unit
) : RecyclerView.Adapter<DownloadedFilesAdapter.Holder>() {

    private var items: List<DownloadedItem> = emptyList()
    private val dateFmt = SimpleDateFormat("yyyy-MM-dd HH:mm", Locale.getDefault())

    fun submitList(newItems: List<DownloadedItem>) {
        items = newItems
        notifyDataSetChanged()
    }

    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): Holder {
        val binding = ItemDownloadedFileBinding.inflate(LayoutInflater.from(parent.context), parent, false)
        return Holder(binding)
    }

    override fun onBindViewHolder(holder: Holder, position: Int) {
        holder.bind(items[position])
    }

    override fun getItemCount(): Int = items.size

    inner class Holder(private val b: ItemDownloadedFileBinding) : RecyclerView.ViewHolder(b.root) {
        fun bind(item: DownloadedItem) {
            val ctx = b.root.context
            b.tvFileName.text = item.displayName
            val sizeText = Formatter.formatShortFileSize(ctx, item.sizeBytes)
            val dateText = if (item.dateModifiedSec > 0) {
                dateFmt.format(Date(item.dateModifiedSec * 1000L))
            } else {
                ""
            }
            b.tvFileMeta.text = listOf(sizeText, item.mimeType, dateText)
                .filter { it.isNotBlank() }
                .joinToString(" · ")
            b.btnOpenFile.setOnClickListener { onOpen(item) }
            b.btnShareFile.setOnClickListener { onShare(item) }
            b.btnDeleteFile.setOnClickListener { onDelete(item) }
        }
    }
}
