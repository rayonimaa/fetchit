package io.fetchit.android

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import kotlin.io.path.createTempDirectory

class StoragePublisherTest {
    @Test
    fun cleansOnlyStaleStagingDirsAndCollectsMediaFiles() {
        val root = createTempDirectory("fetchit-stage-test").toFile()
        try {
            val stale = File(root, ".staging_123").apply { mkdirs() }
            File(stale, "leftover.part").writeText("partial")
            val active = File(root, ".staging_456").apply { mkdirs() }
            val media = File(active, "song.mp3").apply { writeText("audio") }
            File(active, "song.mp3.part").writeText("partial")
            val saved = File(root, "existing.mp4").apply { writeText("video") }

            val collected = StoragePublisher.collectOutputFiles(active)
            assertEquals(listOf(media), collected)

            StoragePublisher.cleanStaleStagingDirs(root)
            assertFalse(stale.exists())
            assertFalse(active.exists())
            assertTrue(saved.exists())
        } finally {
            root.deleteRecursively()
        }
    }
}
