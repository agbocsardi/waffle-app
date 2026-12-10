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
/// them as a local HLS playlist, and the numbers below are wall time from the
/// call into AVFoundation to the first frame at the new position.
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
    /// Time from opening to the first frame.
    private(set) var openMs: Double?
    /// Every seek, in the order run.
    private(set) var measurements: [Measurement] = []
    /// Buffering waits longer than a quarter second, after opening.
    private(set) var stalls = 0
    /// One line for the screen: what is happening, or the last timing.
    private(set) var status = "Preparing…"
    private(set) var failed: String?

    private var server: EncryptedMediaServer?
    private var timeObserver: Any?
    private var itemStatus: NSKeyValueObservation?
    private var openStarted: Date?
    private var pendingSeek: (label: String, target: Double, started: Date)?
    private var waitingSince: Date?

    /// Opens the fixture, starts delivery and begins playback. The clock starts
    /// before the core opens the record, so the number covers the whole path.
    func open() async {
        openStarted = Date()
        status = "Opening the encrypted demo…"
        do {
            let folder = try EncryptedMediaSession.bundledDemoFolder()
            let session = EncryptedMediaSession(folder: folder)
            try await session.open()
            duration = Double(await session.durationMs) / 1000
            let server = try await EncryptedMediaServer.start(session: session)
            self.server = server
            let item = AVPlayerItem(url: server.playlistURL)
            player.replaceCurrentItem(with: item)
            observe(item)
            addTimeObserver()
            player.play()
            status = "Waiting for the first frame…"
        } catch {
            failed = error.localizedDescription
            status = "Failed"
        }
    }

    func close() {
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
        // 30 times a second, so a first frame is noticed within ~33 ms.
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

        // The first frame of the open: playback is moving and has left zero.
        if openMs == nil, let openStarted, seconds > 0, isPlaying {
            let milliseconds = Date().timeIntervalSince(openStarted) * 1000
            openMs = milliseconds
            status = String(format: "First frame after %.0f ms", milliseconds)
            spikeLog.info("open → first frame \(milliseconds, format: .fixed(precision: 0)) ms")
        }

        // The first frame of a seek: playback has resumed and the time is the
        // one asked for (within a frame), not the position it left.
        if let pending = pendingSeek, isPlaying, abs(seconds - pending.target) < 0.2 {
            let milliseconds = Date().timeIntervalSince(pending.started) * 1000
            pendingSeek = nil
            measurements.append(Measurement(label: pending.label, milliseconds: milliseconds))
            status = String(format: "%@ → first frame %.0f ms", pending.label, milliseconds)
            spikeLog.info("seek \(pending.label) → first frame \(milliseconds, format: .fixed(precision: 0)) ms")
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
