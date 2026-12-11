import AVFoundation
import Observation

/// Playback for one sitting: the waffles in order, and the note lines typed
/// while they play (`design/ui-build.md`, screen 10).
@Observable
@MainActor
final class PlayerModel {
    /// A line typed while watching, stamped with the playback time of the
    /// waffle it was typed over, and who sent that waffle.
    struct Note: Identifiable, Hashable {
        let id = UUID()
        var seconds: TimeInterval
        var text: String
        var sender: String

        /// "0:09 wait is that the new flat??", with the sender's name when a
        /// group's notes are copied out.
        func line(prefixSender: Bool) -> String {
            let stamp = Formats.duration(seconds)
            return prefixSender ? "\(stamp) \(sender): \(text)" : "\(stamp) \(text)"
        }
    }

    let player = AVPlayer()

    private(set) var waffles: [Waffle]
    private(set) var index = 0
    private(set) var currentTime: TimeInterval = 0
    private(set) var isPlaying = false
    /// The current waffle has played past its first frame, so the player
    /// layer is showing video rather than black. Until then the screen shows
    /// the waffle's still.
    private(set) var hasFirstFrame = false
    /// True once the last waffle has ended: the After sheet.
    private(set) var hasReachedEnd = false
    private(set) var notes: [Note] = []

    /// The line being typed. Lives here so the field survives a waffle change.
    var draft = ""

    private let store: WaffleStore
    private var clipDurations: [Waffle.ID: TimeInterval] = [:]
    private var portraitClips: [Waffle.ID: Bool] = [:]
    /// Parsed clips, so moving to the next or previous waffle starts at once
    /// instead of reading the file's header first.
    private var assets: [Waffle.ID: AVURLAsset] = [:]
    private var timeObserver: Any?
    private var endObserver: NSObjectProtocol?
    private var pausedForTyping = false
    private var typingAnchor: TimeInterval?

    init(waffles: [Waffle], store: WaffleStore) {
        self.waffles = waffles
        self.store = store
        MediaAudio.prepareForPlayback()
        // Every clip here is a local file: there is no network to buffer
        // against, so start on the first decodable frame.
        player.automaticallyWaitsToMinimizeStalling = false
        addTimeObserver()
        load(0, autoplay: true)
    }

    var current: Waffle? {
        waffles.indices.contains(index) ? waffles[index] : nil
    }

    /// The clip's real length once it is known, the store's estimate before.
    var duration: TimeInterval {
        guard let current else { return 0 }
        return clipDurations[current.id] ?? current.duration
    }

    /// Portrait clips fill the screen; a landscape one is letterboxed. Nothing
    /// is ever stretched (`design/ui-build.md`, "Look").
    var isPortrait: Bool {
        current.flatMap { portraitClips[$0.id] } ?? true
    }

    /// How far through segment `segment` the sitting is: past ones full, the
    /// current one by playback, future ones empty.
    func progress(at segment: Int) -> Double {
        if segment < index { return 1 }
        guard segment == index else { return 0 }
        let length = duration
        guard length > 0 else { return 0 }
        return min(1, max(0, currentTime / length))
    }

    // MARK: - Playback

    func play() {
        guard !hasReachedEnd else { return }
        player.play()
        isPlaying = true
    }

    func pause() {
        player.pause()
        isPlaying = false
    }

    func togglePlayback() {
        isPlaying ? pause() : play()
    }

    /// The right third: the next waffle, and leaving this one counts as watching
    /// it. On the last waffle it ends the sitting.
    func next() {
        // A line typed but not sent belongs to the waffle it was typed over.
        submitNote()
        guard index + 1 < waffles.count else {
            finish()
            return
        }
        markSeen(waffles[index])
        load(index + 1, autoplay: true)
    }

    /// The left third: back to the previous waffle, or to the start of the first.
    func previous() {
        submitNote()
        guard index > 0 else {
            player.seek(to: .zero)
            currentTime = 0
            play()
            return
        }
        load(index - 1, autoplay: true)
    }

    func stop() {
        player.pause()
        isPlaying = false
        removeEndObserver()
        if let timeObserver {
            player.removeTimeObserver(timeObserver)
            self.timeObserver = nil
        }
    }

    // MARK: - Notes

    func beginTyping(pauses: Bool) {
        typingAnchor = currentTime
        guard pauses, isPlaying else { return }
        pausedForTyping = true
        pause()
    }

    func endTyping(resumes: Bool) {
        typingAnchor = nil
        guard pausedForTyping else { return }
        pausedForTyping = false
        if resumes { play() }
    }

    func submitNote() {
        let text = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, let current else { return }
        notes.append(
            Note(seconds: typingAnchor ?? currentTime, text: text, sender: current.author.name)
        )
        draft = ""
        // The next line is typed from here, not from where this one started.
        typingAnchor = currentTime
    }

    func copyText() -> String {
        notes.map { $0.line(prefixSender: false) }.joined(separator: "\n")
    }

    // MARK: - Another conversation

    /// The After sheet's "Next": same screen, the other conversation's unseen
    /// waffles. Notes belong to the ones just watched, so they go.
    func reset(to waffles: [Waffle]) {
        guard !waffles.isEmpty else { return }
        notes = []
        draft = ""
        typingAnchor = nil
        pausedForTyping = false
        hasReachedEnd = false
        self.waffles = waffles
        load(0, autoplay: true)
    }

    // MARK: - Items

    private func load(_ newIndex: Int, autoplay: Bool) {
        guard waffles.indices.contains(newIndex) else { return }
        removeEndObserver()
        index = newIndex
        currentTime = 0
        hasFirstFrame = false
        typingAnchor = nil

        let waffle = waffles[newIndex]
        let item = AVPlayerItem(asset: asset(for: waffle))
        player.replaceCurrentItem(with: item)
        endObserver = NotificationCenter.default.addObserver(
            forName: AVPlayerItem.didPlayToEndTimeNotification,
            object: item,
            queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.itemDidEnd() }
        }
        inspect(waffle)
        if autoplay { play() }
        // The next waffle is the likely tap: have it parsed before then.
        if waffles.indices.contains(newIndex + 1) {
            inspect(waffles[newIndex + 1])
        }
    }

    private func asset(for waffle: Waffle) -> AVURLAsset {
        if let asset = assets[waffle.id] {
            return asset
        }
        let asset = AVURLAsset(url: waffle.fileURL)
        assets[waffle.id] = asset
        return asset
    }

    private func itemDidEnd() {
        // The clip ending is the player moving on: keep what was typed.
        submitNote()
        markSeen(waffles[index])
        guard index + 1 < waffles.count else {
            isPlaying = false
            hasReachedEnd = true
            return
        }
        load(index + 1, autoplay: true)
    }

    private func finish() {
        markSeen(waffles[index])
        isPlaying = false
        hasReachedEnd = true
    }

    private func markSeen(_ waffle: Waffle) {
        store.markSeen([waffle.id])
    }

    /// Asks the clip how long it is and which way up, so the segment bar and the
    /// fill rule match the file rather than the store's estimate. Loading these
    /// also parses the file, which is what makes a preloaded clip start at once.
    private func inspect(_ waffle: Waffle) {
        let id = waffle.id
        guard clipDurations[id] == nil else { return }
        let asset = asset(for: waffle)
        Task { [weak self] in
            guard let track = try? await asset.loadTracks(withMediaType: .video).first else { return }
            guard let size = try? await track.load(.naturalSize),
                  let transform = try? await track.load(.preferredTransform) else { return }
            let shown = size.applying(transform)
            self?.portraitClips[id] = abs(shown.height) > abs(shown.width)
            guard let seconds = try? await asset.load(.duration) else { return }
            let length = CMTimeGetSeconds(seconds)
            guard length.isFinite, length > 0 else { return }
            self?.clipDurations[id] = length
        }
    }

    private func addTimeObserver() {
        let interval = CMTime(seconds: 0.1, preferredTimescale: 600)
        timeObserver = player.addPeriodicTimeObserver(forInterval: interval, queue: .main) { [weak self] time in
            MainActor.assumeIsolated { self?.ticked(time) }
        }
    }

    private func ticked(_ time: CMTime) {
        let seconds = CMTimeGetSeconds(time)
        guard seconds.isFinite else { return }
        currentTime = min(max(0, seconds), max(duration, 0))
        // Assigned once per waffle, so the still's view is not redrawn per tick.
        if !hasFirstFrame, seconds > 0 {
            hasFirstFrame = true
        }
    }

    private func removeEndObserver() {
        if let endObserver {
            NotificationCenter.default.removeObserver(endObserver)
            self.endObserver = nil
        }
    }
}

/// The app plays clips with the silent switch on, like any video player.
///
/// Every audio session call is a round trip to the media server: setting the
/// category measured 60-95 ms on the simulator, which held the player's first
/// frame back on the main thread. So they all run on one serial queue, in
/// order, and nothing waits for them.
enum MediaAudio {
    /// Capture uses this queue too: an earlier playback request cannot land
    /// after a later camera start and take the microphone's audio category.
    static let queue = DispatchQueue(label: "app.waffle.media", qos: .userInitiated)

    /// At launch: the category only. Activating would stop other apps' audio
    /// just for opening Waffle.
    static func setUp() {
        queue.async { setCategory() }
    }

    /// Before playing. The camera changes the category, so it is checked
    /// again each time.
    static func prepareForPlayback() {
        queue.async {
            setCategory()
            try? AVAudioSession.sharedInstance().setActive(true)
        }
    }

    private static func setCategory() {
        let session = AVAudioSession.sharedInstance()
        if session.category != .playback || session.mode != .moviePlayback {
            try? session.setCategory(.playback, mode: .moviePlayback)
        }
    }
}
