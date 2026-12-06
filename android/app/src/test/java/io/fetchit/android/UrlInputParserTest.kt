package io.fetchit.android

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class UrlInputParserTest {
    @Test
    fun extractsAndDeduplicatesShareSheetUrls() {
        val shared = "Check this out!\nhttps://youtu.be/jNQXAC9IVRw.\nListen: https://open.spotify.com/track/123?si=abc\nhttps://youtu.be/jNQXAC9IVRw"
        val got = UrlInputParser.extractUrls(shared)
        assertEquals(
            listOf("https://youtu.be/jNQXAC9IVRw", "https://open.spotify.com/track/123?si=abc"),
            got
        )
    }

    @Test
    fun parsesAnsiProgressAndFailureSummary() {
        val line1 = "\u001B[36m[1/2]\u001B[0m Resolving https://example.com/a.mp4"
        val u1 = UrlInputParser.parseStdoutLine(line1)
        assertEquals("[1/2] Resolving https://example.com/a.mp4", u1.cleanLine)
        assertEquals(0, u1.progressPercent)
        assertNull(u1.failedCount)

        val line2 = "  1 files · 12.4 MiB · 3s · \u001B[31m1 failed\u001B[0m"
        val u2 = UrlInputParser.parseStdoutLine(line2)
        assertEquals(1, u2.failedCount)
    }
}
