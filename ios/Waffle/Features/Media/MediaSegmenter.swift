import AVFoundation
import Foundation
import Synchronization
import VideoToolbox

/// Transcodes and segments a recorded video into compliant CMAF/fMP4 blobs for
/// `core/uploads`:
/// - Video: HEVC Main profile, <= 720p (long side <= 1280, short side <= 720),
///   aspect ratio preserved, <= 30 fps, 2.5 Mbps bitrate cap, 2 s keyframes.
/// - Audio: AAC-LC 64 kbps.
/// - Segments: `init.mp4`, `seg-0.m4s`..`seg-(n-1).m4s`, `durations.json` (`[Int64]` ms).
/// One segment's actual timeline data, used to enforce sync-sample starts and
/// >= 6 s boundaries independently of AVAssetWriter's preferred interval.
struct SegmentTimelineSample: Equatable, Sendable {
    let index: Int
    let startSeconds: Double
    let durationSeconds: Double
    let firstVideoSampleIsSync: Bool
}

enum SegmentTimelineValidator {
    static func validate(_ samples: [SegmentTimelineSample]) throws {
        guard !samples.isEmpty else {
            throw MediaSegmenter.SegmenterError.emptyOutput
        }
        for (position, sample) in samples.enumerated() {
            guard sample.index == position else {
                throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                    "segment indices are not sequential"
                )
            }
            guard sample.firstVideoSampleIsSync else {
                throw MediaSegmenter.SegmenterError.nonSyncSegmentStart(index: position)
            }
            guard sample.startSeconds.isFinite, sample.startSeconds >= 0 else {
                throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                    "segment \(position) has an invalid start time"
                )
            }
            let durationMs = Int64((sample.durationSeconds * 1000).rounded())
            guard sample.durationSeconds.isFinite,
                  sample.durationSeconds > 0,
                  durationMs >= 1,
                  durationMs <= MediaSegmenter.maxSegmentDurationMs else {
                throw MediaSegmenter.SegmenterError.invalidSegmentDuration(
                    index: position,
                    milliseconds: durationMs
                )
            }
            if position > 0 {
                let boundary = sample.startSeconds - samples[position - 1].startSeconds
                let minimum = MediaSegmenter.segmentIntervalSeconds
                guard boundary + 0.000_001 >= minimum else {
                    throw MediaSegmenter.SegmenterError.segmentBoundaryTooShort(
                        index: position,
                        actualMs: Int64((boundary * 1000).rounded()),
                        minimumMs: Int64((minimum * 1000).rounded())
                    )
                }
            }
        }
    }
}

enum MediaSegmenter {
    static let maxLongSide = 1280
    static let maxShortSide = 720
    static let maxFPS: Double = 30
    static let maxVideoBitrate = 2_500_000
    static let audioBitrate = 64_000
    static let keyframeIntervalSeconds: Double = 2.0
    static let segmentIntervalSeconds: Double = 6.0
    static let maxSegments = 1000
    static let maxInitBytes = 200_000
    static let maxSegmentBytes = 5_000_000
    static let maxSegmentDurationMs: Int64 = 60_000

    struct StagedMedia: Sendable, Equatable {
        let directory: URL
        let segmentCount: Int
        let durationsMs: [Int64]
        let aspectWidth: Int64
        let aspectHeight: Int64
    }

    struct Dimensions: Sendable, Equatable {
        let encodedWidth: Int
        let encodedHeight: Int
        let displayWidth: Int64
        let displayHeight: Int64
    }

    enum SegmenterError: Error, LocalizedError, Equatable {
        case noVideoTrack
        case invalidDimensions
        case writerSetupFailed(String)
        case emptyOutput
        case invalidSegmentDuration(index: Int, milliseconds: Int64)
        case nonSyncSegmentStart(index: Int)
        case segmentBoundaryTooShort(index: Int, actualMs: Int64, minimumMs: Int64)
        case invalidSegmentTimeline(String)
        case segmentLimitExceeded(count: Int)
        case blobTooLarge(name: String, bytes: Int, limit: Int)

        var errorDescription: String? {
            switch self {
            case .noVideoTrack:
                "The recording has no video track."
            case .invalidDimensions:
                "Could not determine valid video dimensions."
            case let .writerSetupFailed(message):
                "Could not prepare video for upload: \(message)"
            case .emptyOutput:
                "Video segmentation produced no playable segments."
            case let .invalidSegmentDuration(index, milliseconds):
                "Segment \(index) has an out-of-range duration (\(milliseconds) ms)."
            case let .nonSyncSegmentStart(index):
                "Segment \(index) does not start on a keyframe."
            case let .segmentBoundaryTooShort(index, actualMs, minimumMs):
                "Segment \(index) starts too early (\(actualMs) ms after the previous start; minimum is \(minimumMs) ms)."
            case let .invalidSegmentTimeline(message):
                "The segmented media is not valid: \(message)"
            case let .segmentLimitExceeded(count):
                "Video exceeded the maximum \(MediaSegmenter.maxSegments) segments (\(count))."
            case let .blobTooLarge(name, bytes, limit):
                "Segment \(name) exceeded the \(limit)-byte limit (\(bytes) bytes)."
            }
        }
    }

    /// Computes HEVC-safe even encoded dimensions (in natural track space) and
    /// upright display aspect dimensions, preserving aspect ratio and capping
    /// at 720p (long side <= 1280, short side <= 720).
    static func computeDimensions(naturalSize: CGSize, preferredTransform: CGAffineTransform) throws -> Dimensions {
        let rawW = abs(naturalSize.width)
        let rawH = abs(naturalSize.height)
        guard rawW > 0, rawH > 0 else { throw SegmenterError.invalidDimensions }

        let longSide = max(rawW, rawH)
        let shortSide = min(rawW, rawH)
        let scale = min(
            1.0,
            CGFloat(maxLongSide) / longSide,
            CGFloat(maxShortSide) / shortSide
        )

        let encodedW = evenDimension(rawW * scale)
        let encodedH = evenDimension(rawH * scale)

        let rotated = CGSize(width: encodedW, height: encodedH).applying(preferredTransform)
        let displayW = Int64(max(2, abs(rotated.width).rounded()))
        let displayH = Int64(max(2, abs(rotated.height).rounded()))

        return Dimensions(
            encodedWidth: encodedW,
            encodedHeight: encodedH,
            displayWidth: displayW,
            displayHeight: displayH
        )
    }

    private static func evenDimension(_ value: CGFloat) -> Int {
        let rounded = Int(value.rounded())
        let even = rounded - (rounded % 2)
        return max(2, even)
    }

    /// Transcodes and segments `inputURL` into `outputDirectory`, producing
    /// `init.mp4`, `seg-0.m4s`..., and `durations.json`.
    static func segment(inputURL: URL, outputDirectory: URL) async throws -> StagedMedia {
        try FileManager.default.createDirectory(at: outputDirectory, withIntermediateDirectories: true)

        let asset = AVURLAsset(url: inputURL)
        guard let videoTrack = try await asset.loadTracks(withMediaType: .video).first else {
            throw SegmenterError.noVideoTrack
        }
        let naturalSize = try await videoTrack.load(.naturalSize)
        let preferredTransform = try await videoTrack.load(.preferredTransform)
        let dims = try computeDimensions(naturalSize: naturalSize, preferredTransform: preferredTransform)
        let audioTrack = try await asset.loadTracks(withMediaType: .audio).first

        let reader = try AVAssetReader(asset: asset)
        let videoReaderOutput = AVAssetReaderTrackOutput(
            track: videoTrack,
            outputSettings: [
                kCVPixelBufferPixelFormatTypeKey as String: kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange,
            ]
        )
        videoReaderOutput.alwaysCopiesSampleData = false
        guard reader.canAdd(videoReaderOutput) else {
            throw SegmenterError.writerSetupFailed("Cannot read video track.")
        }
        reader.add(videoReaderOutput)

        var audioReaderOutput: AVAssetReaderTrackOutput?
        if let audioTrack {
            let output = AVAssetReaderTrackOutput(
                track: audioTrack,
                outputSettings: [
                    AVFormatIDKey: kAudioFormatLinearPCM,
                    AVLinearPCMBitDepthKey: 16,
                    AVLinearPCMIsBigEndianKey: false,
                    AVLinearPCMIsFloatKey: false,
                    AVLinearPCMIsNonInterleaved: false,
                ]
            )
            output.alwaysCopiesSampleData = false
            if reader.canAdd(output) {
                reader.add(output)
                audioReaderOutput = output
            }
        }

        let writer = AVAssetWriter(contentType: .mpeg4Movie)
        writer.outputFileTypeProfile = .mpeg4AppleHLS
        writer.preferredOutputSegmentInterval = CMTime(seconds: segmentIntervalSeconds, preferredTimescale: 600)
        writer.initialSegmentStartTime = .zero
        writer.shouldOptimizeForNetworkUse = false

        let collector = SegmentCollector(outputDirectory: outputDirectory)
        writer.delegate = collector

        let videoSettings: [String: Any] = [
            AVVideoCodecKey: AVVideoCodecType.hevc,
            AVVideoWidthKey: dims.encodedWidth,
            AVVideoHeightKey: dims.encodedHeight,
            AVVideoCompressionPropertiesKey: [
                AVVideoAverageBitRateKey: maxVideoBitrate,
                AVVideoMaxKeyFrameIntervalDurationKey: keyframeIntervalSeconds,
                AVVideoExpectedSourceFrameRateKey: Int(maxFPS),
                AVVideoProfileLevelKey: kVTProfileLevel_HEVC_Main_AutoLevel as String,
            ],
        ]
        let videoWriterInput = AVAssetWriterInput(mediaType: .video, outputSettings: videoSettings)
        videoWriterInput.expectsMediaDataInRealTime = false
        videoWriterInput.transform = preferredTransform
        guard writer.canAdd(videoWriterInput) else {
            throw SegmenterError.writerSetupFailed("HEVC writer input rejected.")
        }
        writer.add(videoWriterInput)

        var audioWriterInput: AVAssetWriterInput?
        if audioReaderOutput != nil {
            let audioSettings: [String: Any] = [
                AVFormatIDKey: kAudioFormatMPEG4AAC,
                AVEncoderBitRateKey: audioBitrate,
                AVNumberOfChannelsKey: 1,
                AVSampleRateKey: 44_100,
            ]
            let input = AVAssetWriterInput(mediaType: .audio, outputSettings: audioSettings)
            input.expectsMediaDataInRealTime = false
            if writer.canAdd(input) {
                writer.add(input)
                audioWriterInput = input
            }
        }

        guard writer.startWriting() else {
            throw SegmenterError.writerSetupFailed(writer.error?.localizedDescription ?? "startWriting failed.")
        }
        guard reader.startReading() else {
            writer.cancelWriting()
            throw SegmenterError.writerSetupFailed(reader.error?.localizedDescription ?? "startReading failed.")
        }
        writer.startSession(atSourceTime: .zero)

        let pumpQueue = DispatchQueue(label: "app.waffle.media-segmenter")
        try await pump(
            videoReader: videoReaderOutput,
            videoWriter: videoWriterInput,
            audioReader: audioReaderOutput,
            audioWriter: audioWriterInput,
            queue: pumpQueue
        )

        if Task.isCancelled {
            reader.cancelReading()
            writer.cancelWriting()
            throw CancellationError()
        }
        if reader.status == .failed {
            writer.cancelWriting()
            throw reader.error ?? SegmenterError.writerSetupFailed("Asset reader failed.")
        }

        await writer.finishWriting()
        if writer.status == .failed {
            throw writer.error ?? SegmenterError.writerSetupFailed("Asset writer failed.")
        }

        let result = try collector.finishDurations()
        return StagedMedia(
            directory: outputDirectory,
            segmentCount: result.count,
            durationsMs: result,
            aspectWidth: dims.displayWidth,
            aspectHeight: dims.displayHeight
        )
    }

    private struct PumpTracks: @unchecked Sendable {
        let videoReader: AVAssetReaderTrackOutput
        let videoWriter: AVAssetWriterInput
        let audioReader: AVAssetReaderTrackOutput?
        let audioWriter: AVAssetWriterInput?
    }

    private static func pump(
        videoReader: AVAssetReaderTrackOutput,
        videoWriter: AVAssetWriterInput,
        audioReader: AVAssetReaderTrackOutput?,
        audioWriter: AVAssetWriterInput?,
        queue: DispatchQueue
    ) async throws {
        // Minimum frame spacing to enforce <= 30 fps when source exceeds 30 fps.
        let minFrameInterval = 1.0 / (maxFPS + 1.0)
        let tracks = PumpTracks(
            videoReader: videoReader,
            videoWriter: videoWriter,
            audioReader: audioReader,
            audioWriter: audioWriter
        )

        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            let videoDone = Mutex(false)
            let audioDone = Mutex(tracks.audioReader == nil || tracks.audioWriter == nil)
            let finished = Mutex(false)

            let finishIfBothDone: @Sendable () -> Void = {
                let bothDone = videoDone.withLock { $0 } && audioDone.withLock { $0 }
                guard bothDone else { return }
                let shouldResume = finished.withLock { already in
                    if already { return false }
                    already = true
                    return true
                }
                if shouldResume {
                    continuation.resume()
                }
            }

            let lastVideoPTS = Mutex<Double?>(nil)
            tracks.videoWriter.requestMediaDataWhenReady(on: queue) {
                while tracks.videoWriter.isReadyForMoreMediaData {
                    guard let sample = tracks.videoReader.copyNextSampleBuffer() else {
                        tracks.videoWriter.markAsFinished()
                        videoDone.withLock { $0 = true }
                        finishIfBothDone()
                        return
                    }
                    let pts = CMSampleBufferGetPresentationTimeStamp(sample).seconds
                    if pts.isFinite {
                        let skip = lastVideoPTS.withLock { last -> Bool in
                            if let last, pts - last < minFrameInterval {
                                return true
                            }
                            last = pts
                            return false
                        }
                        if skip { continue }
                    }
                    if !tracks.videoWriter.append(sample) {
                        tracks.videoWriter.markAsFinished()
                        videoDone.withLock { $0 = true }
                        finishIfBothDone()
                        return
                    }
                }
            }

            if tracks.audioReader != nil, tracks.audioWriter != nil {
                tracks.audioWriter?.requestMediaDataWhenReady(on: queue) {
                    guard let audioReader = tracks.audioReader, let audioWriter = tracks.audioWriter else {
                        return
                    }
                    while audioWriter.isReadyForMoreMediaData {
                        guard let sample = audioReader.copyNextSampleBuffer() else {
                            audioWriter.markAsFinished()
                            audioDone.withLock { $0 = true }
                            finishIfBothDone()
                            return
                        }
                        if !audioWriter.append(sample) {
                            audioWriter.markAsFinished()
                            audioDone.withLock { $0 = true }
                            finishIfBothDone()
                            return
                        }
                    }
                }
            }
        }
    }
}

private final class SegmentCollector: NSObject, AVAssetWriterDelegate, @unchecked Sendable {
    private struct State {
        var hasInit = false
        var initInfo: FMP4Initialization?
        var durationsMs: [Int64] = []
        var timeline: [SegmentTimelineSample] = []
        var writeError: Error?
    }

    private let outputDirectory: URL
    private let state = Mutex(State())

    init(outputDirectory: URL) {
        self.outputDirectory = outputDirectory
    }

    func assetWriter(
        _ writer: AVAssetWriter,
        didOutputSegmentData segmentData: Data,
        segmentType: AVAssetSegmentType,
        segmentReport: AVAssetSegmentReport?
    ) {
        state.withLock { state in
            guard state.writeError == nil else { return }
            do {
                switch segmentType {
                case .initialization:
                    guard segmentData.count <= MediaSegmenter.maxInitBytes else {
                        throw MediaSegmenter.SegmenterError.blobTooLarge(
                            name: "init.mp4",
                            bytes: segmentData.count,
                            limit: MediaSegmenter.maxInitBytes
                        )
                    }
                    guard let info = FMP4Inspector.inspectInitialization(segmentData) else {
                        throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                            "initialization segment could not be parsed"
                        )
                    }
                    let initURL = outputDirectory.appending(path: "init.mp4")
                    try segmentData.write(to: initURL, options: .atomic)
                    state.hasInit = true
                    state.initInfo = info
                case .separable:
                    let index = state.durationsMs.count
                    guard index < MediaSegmenter.maxSegments else {
                        throw MediaSegmenter.SegmenterError.segmentLimitExceeded(count: index + 1)
                    }
                    let segName = "seg-\(index).m4s"
                    guard segmentData.count <= MediaSegmenter.maxSegmentBytes else {
                        throw MediaSegmenter.SegmenterError.blobTooLarge(
                            name: segName,
                            bytes: segmentData.count,
                            limit: MediaSegmenter.maxSegmentBytes
                        )
                    }
                    let ms = try Self.strictDurationMs(from: segmentReport, index: index)
                    guard let initInfo = state.initInfo,
                          let inspection = FMP4Inspector.inspectSegment(segmentData, initialization: initInfo) else {
                        throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                            "segment \(index) could not be parsed for sync-sample verification"
                        )
                    }
                    let reportSample = try Self.firstVideoSample(from: segmentReport, index: index)
                    guard reportSample.isSync, inspection.firstVideoSampleIsSync else {
                        throw MediaSegmenter.SegmenterError.nonSyncSegmentStart(index: index)
                    }
                    let startSeconds = inspection.firstVideoSampleStartSeconds
                    guard startSeconds.isFinite, startSeconds >= 0 else {
                        throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                            "segment \(index) has an invalid sync-sample start time"
                        )
                    }
                    if let previous = state.timeline.last {
                        let boundary = startSeconds - previous.startSeconds
                        let minimum = MediaSegmenter.segmentIntervalSeconds
                        guard boundary + 0.000_001 >= minimum else {
                            throw MediaSegmenter.SegmenterError.segmentBoundaryTooShort(
                                index: index,
                                actualMs: Int64((boundary * 1000).rounded()),
                                minimumMs: Int64((minimum * 1000).rounded())
                            )
                        }
                    }
                    let segURL = outputDirectory.appending(path: segName)
                    try segmentData.write(to: segURL, options: .atomic)
                    state.durationsMs.append(ms)
                    state.timeline.append(
                        SegmentTimelineSample(
                            index: index,
                            startSeconds: startSeconds,
                            durationSeconds: Double(ms) / 1000,
                            firstVideoSampleIsSync: true
                        )
                    )
                @unknown default:
                    break
                }
            } catch {
                state.writeError = error
            }
        }
    }

    func finishDurations() throws -> [Int64] {
        let snapshot = state.withLock { $0 }
        if let error = snapshot.writeError {
            throw error
        }
        guard snapshot.hasInit, !snapshot.durationsMs.isEmpty else {
            throw MediaSegmenter.SegmenterError.emptyOutput
        }
        guard snapshot.timeline.count == snapshot.durationsMs.count else {
            throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                "segment timeline count does not match durations"
            )
        }
        try SegmentTimelineValidator.validate(snapshot.timeline)
        let encoded = try JSONEncoder().encode(snapshot.durationsMs)
        try encoded.write(to: outputDirectory.appending(path: "durations.json"), options: .atomic)
        return snapshot.durationsMs
    }

    private static func firstVideoSample(
        from report: AVAssetSegmentReport?,
        index: Int
    ) throws -> (isSync: Bool, presentationTimeSeconds: Double) {
        guard let report,
              let videoReport = report.trackReports.first(where: { $0.mediaType == .video })
        else {
            throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                "segment \(index) has no video track report"
            )
        }
        guard let first = videoReport.firstVideoSampleInformation else {
            throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                "segment \(index) has no first video sample information"
            )
        }
        let seconds = CMTimeGetSeconds(first.presentationTimeStamp)
        guard seconds.isFinite else {
            throw MediaSegmenter.SegmenterError.invalidSegmentTimeline(
                "segment \(index) has an invalid first video sample timestamp"
            )
        }
        return (first.isSyncSample, seconds)
    }

    /// Reads the actual segment duration from `AVAssetSegmentReport` without
    /// fabricating or clamping out-of-range durations.
    private static func strictDurationMs(from report: AVAssetSegmentReport?, index: Int) throws -> Int64 {
        guard let report else {
            throw MediaSegmenter.SegmenterError.invalidSegmentDuration(index: index, milliseconds: 0)
        }
        let videoReport = report.trackReports.first(where: { $0.mediaType == .video })
            ?? report.trackReports.first
        guard let duration = videoReport?.duration else {
            throw MediaSegmenter.SegmenterError.invalidSegmentDuration(index: index, milliseconds: 0)
        }
        let seconds = CMTimeGetSeconds(duration)
        guard seconds.isFinite, seconds > 0 else {
            throw MediaSegmenter.SegmenterError.invalidSegmentDuration(index: index, milliseconds: 0)
        }
        let ms = Int64((seconds * 1000).rounded())
        guard ms >= 1, ms <= MediaSegmenter.maxSegmentDurationMs else {
            throw MediaSegmenter.SegmenterError.invalidSegmentDuration(index: index, milliseconds: ms)
        }
        return ms
    }
}
