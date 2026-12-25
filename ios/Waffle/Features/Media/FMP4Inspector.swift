import Foundation

/// Minimal ISO BMFF / fragmented-MP4 inspector used to verify the actual
/// bytes AVAssetWriter emits: the video track's first sample in every segment
/// must be a sync sample, and segment boundaries must come from real sync
/// sample start times rather than only `preferredOutputSegmentInterval`.
struct FMP4Initialization: Equatable, Sendable {
    let videoTrackID: UInt32
    let videoTimescale: UInt32
    let videoDefaultSampleFlags: UInt32
}

struct FMP4SegmentInspection: Equatable, Sendable {
    let firstVideoSampleStartSeconds: Double
    let firstVideoSampleIsSync: Bool
}

enum FMP4Inspector {
    private struct Box {
        let type: String
        let payloadStart: Int
        let payloadEnd: Int
    }

    static func inspectInitialization(_ data: Data) -> FMP4Initialization? {
        let bytes = [UInt8](data)
        let roots = boxes(bytes, 0, bytes.count)
        guard let moov = roots.first(where: { $0.type == "moov" }) else { return nil }
        let moovChildren = boxes(bytes, moov.payloadStart, moov.payloadEnd)

        var trexDefaults: [UInt32: UInt32] = [:]
        if let mvex = moovChildren.first(where: { $0.type == "mvex" }) {
            for child in boxes(bytes, mvex.payloadStart, mvex.payloadEnd) where child.type == "trex" {
                guard let trackID = readU32(bytes, child.payloadStart + 4),
                      let flags = readU32(bytes, child.payloadStart + 20) else { continue }
                trexDefaults[trackID] = flags
            }
        }

        for trak in moovChildren where trak.type == "trak" {
            let children = boxes(bytes, trak.payloadStart, trak.payloadEnd)
            guard let tkhd = children.first(where: { $0.type == "tkhd" }),
                  let mdia = children.first(where: { $0.type == "mdia" }) else { continue }
            let tkhdVersion = byte(bytes, tkhd.payloadStart)
            let trackIDOffset = tkhdVersion == 1 ? 20 : 12
            guard let trackID = readU32(bytes, tkhd.payloadStart + trackIDOffset) else { continue }
            let mdiaChildren = boxes(bytes, mdia.payloadStart, mdia.payloadEnd)
            guard let hdlr = mdiaChildren.first(where: { $0.type == "hdlr" }),
                  let handlerStart = safeRange(hdlr.payloadStart + 8, 4, bytes.count),
                  let handler = fourCC(bytes, handlerStart.lowerBound),
                  handler == "vide" else { continue }
            guard let mdhd = mdiaChildren.first(where: { $0.type == "mdhd" }) else { continue }
            let mdhdVersion = byte(bytes, mdhd.payloadStart)
            let timescaleOffset = mdhdVersion == 1 ? 20 : 12
            guard let timescale = readU32(bytes, mdhd.payloadStart + timescaleOffset), timescale > 0 else {
                continue
            }
            return FMP4Initialization(
                videoTrackID: trackID,
                videoTimescale: timescale,
                videoDefaultSampleFlags: trexDefaults[trackID] ?? 0
            )
        }
        return nil
    }

    static func inspectSegment(
        _ data: Data,
        initialization: FMP4Initialization
    ) -> FMP4SegmentInspection? {
        let bytes = [UInt8](data)
        let roots = boxes(bytes, 0, bytes.count)
        guard let moof = roots.first(where: { $0.type == "moof" }) else { return nil }
        for traf in boxes(bytes, moof.payloadStart, moof.payloadEnd) where traf.type == "traf" {
            let children = boxes(bytes, traf.payloadStart, traf.payloadEnd)
            guard let tfhd = children.first(where: { $0.type == "tfhd" }),
                  let tfhdPayload = safeRange(tfhd.payloadStart, tfhd.payloadEnd - tfhd.payloadStart, bytes.count),
                  let tfhdVersionFlags = readU32(bytes, tfhdPayload.lowerBound),
                  let trackID = readU32(bytes, tfhdPayload.lowerBound + 4),
                  trackID == initialization.videoTrackID else {
                continue
            }
            let tfFlags = tfhdVersionFlags & 0x00ff_ffff
            var pos = tfhdPayload.lowerBound + 8
            if tfFlags & 0x000001 != 0 { pos += 8 } // base-data-offset
            if tfFlags & 0x000002 != 0 { pos += 4 } // sample-description-index
            if tfFlags & 0x000008 != 0 { pos += 4 } // default-sample-duration
            if tfFlags & 0x000010 != 0 { pos += 4 } // default-sample-size
            var defaultSampleFlags = initialization.videoDefaultSampleFlags
            if tfFlags & 0x000020 != 0, let flags = readU32(bytes, pos) {
                defaultSampleFlags = flags
            }

            guard let tfdt = children.first(where: { $0.type == "tfdt" }),
                  let tfdtRange = safeRange(tfdt.payloadStart, tfdt.payloadEnd - tfdt.payloadStart, bytes.count) else {
                return nil
            }
            let tfdtVersion = byte(bytes, tfdtRange.lowerBound)
            let baseOffset: UInt64?
            if tfdtVersion == 1 {
                baseOffset = readU64(bytes, tfdtRange.lowerBound + 4)
            } else {
                baseOffset = readU32(bytes, tfdtRange.lowerBound + 4).map(UInt64.init)
            }
            guard let baseTime = baseOffset else { return nil }

            guard let trun = children.first(where: { $0.type == "trun" }),
                  let trunRange = safeRange(trun.payloadStart, trun.payloadEnd - trun.payloadStart, bytes.count),
                  let trunVersionFlags = readU32(bytes, trunRange.lowerBound),
                  let sampleCount = readU32(bytes, trunRange.lowerBound + 4),
                  sampleCount > 0 else {
                return nil
            }
            let trFlags = trunVersionFlags & 0x00ff_ffff
            var trunPos = trunRange.lowerBound + 8
            if trFlags & 0x000001 != 0 { trunPos += 4 } // data-offset
            var firstSampleFlags: UInt32?
            if trFlags & 0x000004 != 0 {
                guard let flags = readU32(bytes, trunPos) else { return nil }
                firstSampleFlags = flags
                trunPos += 4
            }
            if firstSampleFlags == nil, trFlags & 0x000400 != 0 {
                // Per-sample fields begin with duration/size before flags.
                var fieldPos = trunPos
                if trFlags & 0x000100 != 0 { fieldPos += 4 }
                if trFlags & 0x000200 != 0 { fieldPos += 4 }
                guard let flags = readU32(bytes, fieldPos) else { return nil }
                firstSampleFlags = flags
            }
            let flags = firstSampleFlags ?? defaultSampleFlags
            let isSync = (flags & 0x0001_0000) == 0
            let startSeconds = Double(baseTime) / Double(initialization.videoTimescale)
            return FMP4SegmentInspection(
                firstVideoSampleStartSeconds: startSeconds,
                firstVideoSampleIsSync: isSync
            )
        }
        return nil
    }

    // MARK: - Box primitives

    private static func boxes(_ bytes: [UInt8], _ start: Int, _ end: Int) -> [Box] {
        var result: [Box] = []
        var offset = start
        while offset + 8 <= end {
            guard let size32 = readU32(bytes, offset),
                  let type = fourCC(bytes, offset + 4) else { break }
            var header = 8
            var size = Int(size32)
            if size32 == 1 {
                guard offset + 16 <= end, let extended = readU64(bytes, offset + 8) else { break }
                guard extended <= UInt64(Int.max) else { break }
                size = Int(extended)
                header = 16
            } else if size32 == 0 {
                size = end - offset
            }
            let payloadStart = offset + header
            guard size >= header, payloadStart <= end, offset + size <= end else { break }
            let payloadEnd = offset + size
            result.append(Box(type: type, payloadStart: payloadStart, payloadEnd: payloadEnd))
            offset = payloadEnd
        }
        return result
    }

    private static func byte(_ bytes: [UInt8], _ at: Int) -> UInt8 {
        guard at >= 0, at < bytes.count else { return 0 }
        return bytes[at]
    }

    private static func safeRange(_ start: Int, _ length: Int, _ total: Int) -> Range<Int>? {
        guard start >= 0, length >= 0, start <= total, start + length <= total else { return nil }
        return start..<(start + length)
    }

    private static func readU32(_ bytes: [UInt8], _ offset: Int) -> UInt32? {
        guard let range = safeRange(offset, 4, bytes.count) else { return nil }
        let b = range.lowerBound
        return (UInt32(bytes[b]) << 24)
            | (UInt32(bytes[b + 1]) << 16)
            | (UInt32(bytes[b + 2]) << 8)
            | UInt32(bytes[b + 3])
    }

    private static func readU64(_ bytes: [UInt8], _ offset: Int) -> UInt64? {
        guard let range = safeRange(offset, 8, bytes.count) else { return nil }
        let b = range.lowerBound
        var value: UInt64 = 0
        for index in 0..<8 {
            value = (value << 8) | UInt64(bytes[b + index])
        }
        return value
    }

    private static func fourCC(_ bytes: [UInt8], _ offset: Int) -> String? {
        guard let range = safeRange(offset, 4, bytes.count) else { return nil }
        let scalars = range.map { Character(UnicodeScalar(bytes[$0])) }
        return String(scalars)
    }
}
