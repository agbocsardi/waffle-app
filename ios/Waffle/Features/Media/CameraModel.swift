import AVFoundation
import Observation
import Synchronization
import SwiftUI

/// What the camera can do right now.
enum CameraStatus: Equatable, Sendable {
    case preparing
    case ready
    case noCamera
    case deniedCamera
    case deniedMicrophone
}

/// The camera, the recording in progress, and the clip waiting for Review
/// (`design/ui-build.md`, screen 12). The session itself lives in `CameraEngine`
/// because `AVCaptureSession` must be driven off the main thread; this is only
/// the main-actor view of it.
@Observable
@MainActor
final class CameraModel {
    /// The length a waffle aims for: the timer turns honey here and recording
    /// carries on (`spec/media.md`, "Recording").
    nonisolated static let targetDuration: TimeInterval = 120
    /// The only hard stop: the lexicon's 1000 segments of about 6 s, roughly
    /// 100 minutes (`spec/media.md`). No normal waffle reaches it.
    nonisolated static let maximumDuration: TimeInterval = 6000

    private(set) var status: CameraStatus = .preparing
    private(set) var position: AVCaptureDevice.Position = .front
    private(set) var isRecording = false
    /// The shutter was pressed and the camera has not answered yet.
    private(set) var isStartingRecording = false
    /// When the file output reported the first frame written; nil until then.
    private var recordingStarted: ContinuousClock.Instant?
    private(set) var elapsed: TimeInterval = 0
    /// The finished clip, from the shutter or the DEBUG demo stand-in.
    private(set) var recordedURL: URL?
    /// Something went wrong and is worth saying on screen.
    private(set) var problem: String?

    /// One session for the whole app: it stays configured between recordings,
    /// so reopening Record only has to start it running. Initial configuration
    /// waits for Record, so launching never touches another app's audio.
    private let engine = CameraEngine.shared
    private var ticker: Task<Void, Never>?
    private var isDiscarded = false

    var session: AVCaptureSession { engine.session }

    /// Asks for the camera and the microphone, then opens the session.
    func start() async {
        guard await Self.requestAccess(.video) else {
            status = .deniedCamera
            return
        }
        guard !isDiscarded, !Task.isCancelled else { return }
        guard await Self.requestAccess(.audio) else {
            status = .deniedMicrophone
            return
        }
        guard !isDiscarded, !Task.isCancelled else { return }
        status = await engine.start(position: position)
    }

    func flip() async {
        guard !isRecording, !isStartingRecording, !isDiscarded else { return }
        let next: AVCaptureDevice.Position = position == .front ? .back : .front
        let opened = await engine.start(position: next)
        guard opened == .ready else {
            status = opened
            return
        }
        position = next
        status = .ready
    }

    /// Starts the take. The camera queue may still be starting the session, so
    /// this waits for it off the main thread instead of blocking the UI.
    func startRecording() async {
        guard status == .ready, !isRecording, !isStartingRecording,
              !isDiscarded, recordedURL == nil else { return }
        isStartingRecording = true
        defer { isStartingRecording = false }
        elapsed = 0
        // The delegate may reach the main actor before startRecording resumes.
        // Clear this before handing the take over, never after its callback.
        recordingStarted = nil
        // A very short or failed take can finish before the await resumes too.
        // Its delegate must be able to clear this without us restoring it later.
        isRecording = true
        let url = Recordings.newMovieURL()
        let started = await engine.startRecording(
            to: url,
            onStart: { [weak self] in
                self?.recordingStarted = .now
            },
            onFinish: { [weak self] finished in
                self?.finished(finished)
            }
        )
        guard !isDiscarded else { return }
        guard started else {
            isRecording = false
            problem = "The camera is not ready to record."
            return
        }
        guard isRecording else { return }
        problem = nil
        // The timer is cosmetic: it counts from the first written frame on the
        // main thread rather than asking the camera queue, and wakes once per
        // shown second, on the second, instead of polling.
        ticker = Task { [weak self] in
            while !Task.isCancelled {
                guard let self, self.isRecording else { return }
                guard let start = self.recordingStarted else {
                    try? await Task.sleep(for: .milliseconds(20))
                    continue
                }
                let whole = Int((ContinuousClock.now - start) / .seconds(1))
                self.elapsed = min(Self.maximumDuration, TimeInterval(whole))
                try? await Task.sleep(until: start + .seconds(whole + 1), clock: .continuous)
            }
        }
    }

    func stopRecording() {
        engine.stopRecording()
    }

    /// Retake: the clip is thrown away and the camera comes back.
    func retake() async {
        guard !isDiscarded else { return }
        if let recordedURL {
            try? FileManager.default.removeItem(at: recordedURL)
        }
        recordedURL = nil
        elapsed = 0
        isRecording = false
        status = .preparing
        status = await engine.start(position: position)
    }

    /// A stand-in clip for a machine without a camera (DEBUG only, see
    /// `RecordView`), so the review and send path can still be walked.
    func useClip(_ url: URL) {
        recordedURL = url
        isRecording = false
        elapsed = 0
    }

    /// Leaving without sending: the take in progress or under review is
    /// deleted, including one that finishes writing after this.
    func discard() {
        isDiscarded = true
        if let recordedURL {
            try? FileManager.default.removeItem(at: recordedURL)
        }
        recordedURL = nil
    }

    func stop() {
        ticker?.cancel()
        ticker = nil
        isRecording = false
        engine.stop()
    }

    private func finished(_ url: URL?) {
        // Review owns playback audio. Stop capture first, on the same queue
        // as playback setup; Retake starts the configured session again.
        // A failed take stays on the camera with Try again, so keep capture
        // running; there is no Review/Retake transition to restart it.
        if url != nil, !isDiscarded { engine.stop() }
        isRecording = false
        ticker?.cancel()
        ticker = nil
        if let url, isDiscarded {
            try? FileManager.default.removeItem(at: url)
        } else if let url {
            recordedURL = url
        } else {
            problem = "That recording did not save. Try again."
        }
    }

    private static func requestAccess(_ media: AVMediaType) async -> Bool {
        switch AVCaptureDevice.authorizationStatus(for: media) {
        case .authorized:
            return true
        case .notDetermined:
            return await AVCaptureDevice.requestAccess(for: media)
        default:
            return false
        }
    }
}

/// One capture session, configured and run on its own serial queue. Nothing
/// here is touched from the main actor: the model hands work in and gets the
/// finished clip back through `onFinish`.
final class CameraEngine: NSObject, @unchecked Sendable {
    static let shared = CameraEngine()

    let session = AVCaptureSession()

    private struct Handlers {
        var onStart: @MainActor () -> Void
        /// Called with the clip, or nil when it did not save.
        var onFinish: @MainActor (URL?) -> Void
    }

    /// Per take, by file, so a take finishing late after Record was closed and
    /// opened again can never reach the new screen.
    private let handlers = Mutex<[URL: Handlers]>([:])

    // Audio category changes and capture transitions must stay in order.
    private let queue = MediaAudio.queue
    private let output = AVCaptureMovieFileOutput()
    private var hasAudioInput = false
    /// The camera the session is set up with; nil until a configuration worked.
    private var configuredPosition: AVCaptureDevice.Position?

    func start(position: AVCaptureDevice.Position) async -> CameraStatus {
        await withCheckedContinuation { continuation in
            queue.async {
                let status = self.configure(position: position)
                if status == .ready, !self.session.isRunning {
                    self.session.startRunning()
                }
                continuation.resume(returning: status)
            }
        }
    }

    func stop() {
        queue.async {
            if self.output.isRecording {
                self.output.stopRecording()
            }
            if self.session.isRunning {
                self.session.stopRunning()
            }
        }
    }

    func startRecording(
        to url: URL,
        onStart: @escaping @MainActor () -> Void,
        onFinish: @escaping @MainActor (URL?) -> Void
    ) async -> Bool {
        await withCheckedContinuation { continuation in
            queue.async {
                guard !self.output.isRecording, self.output.connection(with: .video) != nil else {
                    continuation.resume(returning: false)
                    return
                }
                self.handlers.withLock { $0[url] = Handlers(onStart: onStart, onFinish: onFinish) }
                self.output.startRecording(to: url, recordingDelegate: self)
                continuation.resume(returning: true)
            }
        }
    }

    func stopRecording() {
        queue.async {
            if self.output.isRecording {
                self.output.stopRecording()
            }
        }
    }

    // MARK: - Configuration

    private func configure(position: AVCaptureDevice.Position) -> CameraStatus {
        // Already set up for this camera on the last Record: the session
        // only needs to run.
        if configuredPosition == position {
            return .ready
        }
        configuredPosition = nil
        guard let device = AVCaptureDevice.default(.builtInWideAngleCamera, for: .video, position: position)
            ?? AVCaptureDevice.default(for: .video) else {
            return .noCamera
        }
        guard let video = try? AVCaptureDeviceInput(device: device) else {
            return .noCamera
        }

        session.beginConfiguration()
        defer { session.commitConfiguration() }

        // Only the camera is swapped on a flip; the microphone input stays.
        for case let input as AVCaptureDeviceInput in session.inputs
        where input.device.hasMediaType(.video) {
            session.removeInput(input)
        }
        session.sessionPreset = .hd1280x720

        guard session.canAddInput(video) else { return .noCamera }
        session.addInput(video)

        if !hasAudioInput,
           let microphone = AVCaptureDevice.default(for: .audio),
           let audio = try? AVCaptureDeviceInput(device: microphone),
           session.canAddInput(audio) {
            session.addInput(audio)
            hasAudioInput = true
        }

        if !session.outputs.contains(where: { $0 === output }) {
            guard session.canAddOutput(output) else { return .noCamera }
            session.addOutput(output)
            output.movieFragmentInterval = .invalid
            output.maxRecordedDuration = CMTime(
                seconds: CameraModel.maximumDuration,
                preferredTimescale: 600
            )
        }

        configureEncoding()

        // ≤ 30 fps: a waffle is a minute or two, not a master.
        do {
            try device.lockForConfiguration()
            defer { device.unlockForConfiguration() }
            let fastest = device.activeFormat.videoSupportedFrameRateRanges
                .map(\.maxFrameRate)
                .max() ?? 30
            let step = CMTime(value: 1, timescale: CMTimeScale(min(30, fastest).rounded()))
            device.activeVideoMinFrameDuration = step
            device.activeVideoMaxFrameDuration = step
        } catch {
            // A device that will not take a frame-rate lock still records at its own rate.
        }

        configuredPosition = position
        return .ready
    }

    /// Video as `spec/media.md` asks: HEVC when the hardware has it, capped at
    /// 2.5 Mbps with a keyframe every 2 s, and 64 kbps AAC. Each key is only
    /// handed over when the movie file output says it takes it.
    private func configureEncoding() {
        if let connection = output.connection(with: .video) {
            if connection.isVideoRotationAngleSupported(90) {
                connection.videoRotationAngle = 90
            }

            let codec: AVVideoCodecType =
                output.availableVideoCodecTypes.contains(.hevc) ? .hevc : .h264
            let keys = output.supportedOutputSettingsKeys(for: connection)
            var settings: [String: Any] = [:]
            if keys.contains(AVVideoCodecKey) {
                settings[AVVideoCodecKey] = codec
            }
            // The movie file output documents its compression properties as
            // H.264 only, and an unsupported nested key raises an exception
            // Swift cannot catch. With HEVC the encoder picks its own rate;
            // the 2.5 Mbps cap is applied when the take is segmented for upload.
            if codec == .h264, keys.contains(AVVideoCompressionPropertiesKey) {
                settings[AVVideoCompressionPropertiesKey] = [
                    AVVideoAverageBitRateKey: 2_500_000,
                    AVVideoMaxKeyFrameIntervalDurationKey: 2.0,
                ]
            }
            if !settings.isEmpty {
                output.setOutputSettings(settings, for: connection)
            }
        }

        if let connection = output.connection(with: .audio) {
            let keys = output.supportedOutputSettingsKeys(for: connection)
            if keys.contains(AVEncoderBitRateKey) {
                var settings = output.outputSettings(for: connection)
                settings[AVEncoderBitRateKey] = 64_000
                output.setOutputSettings(settings, for: connection)
            }
        }
    }
}

extension CameraEngine: AVCaptureFileOutputRecordingDelegate {
    func fileOutput(
        _ output: AVCaptureFileOutput,
        didStartRecordingTo fileURL: URL,
        from connections: [AVCaptureConnection]
    ) {
        guard let onStart = handlers.withLock({ $0[fileURL]?.onStart }) else { return }
        Task { @MainActor in
            onStart()
        }
    }

    func fileOutput(
        _ output: AVCaptureFileOutput,
        didFinishRecordingTo outputFileURL: URL,
        from connections: [AVCaptureConnection],
        error: (any Error)?
    ) {
        var saved = error == nil
        if let error = error as NSError? {
            // The hard stop at the maximum length is a finished waffle, not a
            // failure: it is the recorder's own limit, not the camera's.
            if error.domain == AVFoundationErrorDomain,
               error.code == AVError.maximumDurationReached.rawValue {
                saved = true
            } else {
                saved = error.userInfo[AVErrorRecordingSuccessfullyFinishedKey] as? Bool ?? false
            }
        }
        let url: URL? = saved ? outputFileURL : nil
        guard let onFinish = handlers.withLock({ $0.removeValue(forKey: outputFileURL)?.onFinish }) else {
            return
        }
        Task { @MainActor in
            onFinish(url)
        }
    }
}

/// The camera picture, filled into its frame and never stretched.
struct CameraPreview: UIViewRepresentable {
    let session: AVCaptureSession

    func makeUIView(context: Context) -> CameraPreviewView {
        let view = CameraPreviewView()
        view.previewLayer.session = session
        view.previewLayer.videoGravity = .resizeAspectFill
        return view
    }

    func updateUIView(_ view: CameraPreviewView, context: Context) {
        if view.previewLayer.session !== session {
            view.previewLayer.session = session
        }
        if let connection = view.previewLayer.connection,
           connection.videoRotationAngle != 90,
           connection.isVideoRotationAngleSupported(90) {
            connection.videoRotationAngle = 90
        }
    }
}

final class CameraPreviewView: UIView {
    override class var layerClass: AnyClass { AVCaptureVideoPreviewLayer.self }

    var previewLayer: AVCaptureVideoPreviewLayer {
        // `layerClass` above guarantees it.
        layer as! AVCaptureVideoPreviewLayer
    }
}

/// Where a recording lives between the shutter and Send: the app's own
/// Documents, so nothing is shared before the user sends it.
enum Recordings {
    static var directory: URL {
        let directory = URL.documentsDirectory.appending(path: "recordings", directoryHint: .isDirectory)
        try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        return directory
    }

    static func newMovieURL() -> URL {
        directory.appending(path: "\(UUID().uuidString).mp4")
    }

    /// The bundled demo clip, copied where a recording would be, so the rest of
    /// the flow can be walked on a simulator that has no camera. Copied, not
    /// linked: Retake deletes it.
    @MainActor
    static func demoMovieURL() -> URL? {
        let source = MediaClip.demoClip(named: "mum")
        guard FileManager.default.fileExists(atPath: source.path(percentEncoded: false)) else {
            return nil
        }
        let destination = newMovieURL()
        do {
            try FileManager.default.copyItem(at: source, to: destination)
            return destination
        } catch {
            return nil
        }
    }
}
