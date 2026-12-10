#if DEBUG
import AVFoundation
import Observation
import OSLog

/// Console breadcrumbs for the spike screen, readable with `log stream`.
private let spikeLog = Logger(subsystem: "app.waffle.media", category: "encrypted-media")

/// DEBUG-only playback of the bundled encrypted demo, with the timings the
/// media spike needs (`spec/media.md` § The spike must prove, item 2).
///
/// The core decrypts the init and the segments; `EncryptedMediaServer` serves
/// them as a local HLS playlist. Timings use playback position plus `.playing`
/// as a proxy for resumed playback; they do not measure rendered video frames.
@Observable
@MainActor
final class EncryptedPlaybackModel {
    struct Measurement: Identifiable {
        let id = UUID()
        let label: String
        let milliseconds: Double
    }

    let player = AVPlayer()
    private(set) var currentTime: Double = 0
    private(set) var duration: Double = 0
    private(set) var isPlaying = false
    /// Time from opening to playback advancing, not to a rendered frame.
    private(set) var openMs: Double?
    /// Every seek, in the order run.
    private(set) var measurements: [Measurement] = []
    /// Buffering waits longer than a quarter second, after opening.
    private(set) var stalls = 0
    /// One line for the screen: what is happening, or the last timing.
    private(set) var status = "Preparing…"
    private(set) var failed: String?

    private var openID = UUID()
    private var server: EncryptedMediaServer?
    private var timeObserver: Any?
    private var itemStatus: NSKeyValueObservation?
    private var openStarted: Date?
    private var pendingSeek: (label: String, target: Double, started: Date)?
    private var waitingSince: Date?

    /// Opens the fixture, starts delivery and begins playback. The clock starts
    /// before the core opens the record, so the number covers the whole path.
    func open() async {
        close()
        let id = openID
        guard !Task.isCancelled else { return }
        openMs = nil
        measurements = []
        stalls = 0
        failed = nil
        currentTime = 0
        duration = 0
        openStarted = Date()
        status = "Opening the encrypted demo…"
        do {
            let folder = try EncryptedMediaSession.bundledDemoFolder()
            let session = EncryptedMediaSession(folder: folder)
            try await session.open()
            let durationMs = await session.durationMs
            guard !Task.isCancelled, id == openID else { return }
            let server = try await EncryptedMediaServer.start(session: session)
            guard !Task.isCancelled, id == openID else {
                server.stop()
                return
            }
            duration = Double(durationMs) / 1000
            self.server = server
            let item = AVPlayerItem(url: server.playlistURL)
            player.replaceCurrentItem(with: item)
            observe(item)
            addTimeObserver()
            player.play()
            status = "Waiting for playback to advance…"
        } catch {
            guard !Task.isCancelled, id == openID else { return }
            failed = error.localizedDescription
            status = "Failed"
        }
    }

    func close() {
        // Invalidate any opening task suspended in the core or listener start.
        openID = UUID()
        pendingSeek = nil
        waitingSince = nil
        isPlaying = false
        player.pause()
        if let timeObserver {
            player.removeTimeObserver(timeObserver)
        }
        timeObserver = nil
        itemStatus = nil
        player.replaceCurrentItem(with: nil)
        server?.stop()
        server = nil
    }

    /// An exact seek: zero tolerance both ways, so the player must land on the
    /// asked-for time rather than the nearest keyframe.
    func seek(label: String, to seconds: Double) {
        pendingSeek = (label, seconds, Date())
        status = "Seeking to \(label)…"
        player.seek(
            to: CMTime(seconds: seconds, preferredTimescale: 600),
            toleranceBefore: .zero,
            toleranceAfter: .zero
        )
        if player.timeControlStatus != .playing {
            player.play()
        }
    }

    func togglePlayback() {
        if player.timeControlStatus == .playing {
            player.pause()
        } else {
            player.play()
        }
    }

    // MARK: - Timing

    private func addTimeObserver() {
        guard timeObserver == nil else { return }
        // Poll playback position 30 times a second (~33 ms granularity).
        timeObserver = player.addPeriodicTimeObserver(
            forInterval: CMTime(value: 1, timescale: 30),
            queue: .main
        ) { [weak self] time in
            MainActor.assumeIsolated {
                self?.tick(at: time.seconds)
            }
        }
    }

    private func tick(at seconds: Double) {
        guard seconds.isFinite else { return }
        currentTime = seconds
        isPlaying = player.timeControlStatus == .playing

        // A wait for data is a stall only once it is long enough to notice.
        if player.timeControlStatus == .waitingToPlayAtSpecifiedRate, openMs != nil {
            if waitingSince == nil {
                waitingSince = Date()
            }
        } else if let start = waitingSince {
            if Date().timeIntervalSince(start) > 0.25 {
                stalls += 1
            }
            waitingSince = nil
        }

        // Playback-position proxy for opening: playing and past zero. This
        // does not establish when the corresponding video frame was rendered.
        if openMs == nil, let openStarted, seconds > 0, isPlaying {
            let milliseconds = Date().timeIntervalSince(openStarted) * 1000
            openMs = milliseconds
            status = String(format: "Playback advanced after %.0f ms (proxy)", milliseconds)
            spikeLog.info("open → playback position (proxy) \(milliseconds, format: .fixed(precision: 0)) ms")
        }

        // Seek proxy: playback is playing within 0.2 s of the requested time,
        // rather than the position it left. This is not a frame callback.
        if let pending = pendingSeek, isPlaying, abs(seconds - pending.target) < 0.2 {
            let milliseconds = Date().timeIntervalSince(pending.started) * 1000
            pendingSeek = nil
            measurements.append(Measurement(label: pending.label, milliseconds: milliseconds))
            status = String(format: "%@ → playback %.0f ms (proxy)", pending.label, milliseconds)
            spikeLog.info("seek \(pending.label) → playback position (proxy) \(milliseconds, format: .fixed(precision: 0)) ms")
        }
    }

    private func observe(_ item: AVPlayerItem) {
        itemStatus = item.observe(\.status, options: [.initial, .new]) { [weak self] item, _ in
            guard item.status == .failed else { return }
            let message = item.error?.localizedDescription ?? "Playback failed."
            spikeLog.error("item failed: \(item.error.map { "\($0)" } ?? "unknown")")
            Task { @MainActor in
                self?.failed = message
                self?.status = "Failed"
            }
        }
    }
}
#endif
