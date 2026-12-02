package airplay

import (
	"fmt"
	"strconv"
	"strings"
)

type audioConnectionLayout uint8

const (
	audioLayoutControlPort audioConnectionLayout = iota
	audioLayoutStreamConnections
)

type fairPlayRootPlacement uint8

const (
	fairPlayDescriptorOnly fairPlayRootPlacement = iota
	fairPlaySessionRoot
)

type receiverCompatibility struct {
	timing string
	// audioSecurity selects the media key holder for audio and video alike:
	// ChaCha20-Poly1305 for CoreUtils sessions, FairPlay/AES otherwise.
	audioSecurity    audioSecurityMode
	audioConnections audioConnectionLayout
	audioCodec       AudioCodec
	audioRFC2198     bool
	fairPlayRoots    fairPlayRootPlacement
	// recordBeforeMediaSetup permits the control-first RECORD before the audio
	// stream SETUP. Legacy AES video over HAP control must receive its keys
	// before RECORD starts the decoder, so it records after stream setup.
	recordBeforeMediaSetup bool
}

func isMacReceiver(info *ReceiverInfo) bool {
	return info != nil && strings.Contains(strings.ToLower(info.Model), "mac")
}

const (
	// These bit numbers are AirPlay feature indices used by Apple's sender, not
	// receiver fingerprints. Feature 41 advertises PTP and feature 59 advertises
	// the streamConnections audio descriptor.
	featureAudioFormatPCM44100Stereo    uint   = 18
	featureAudioFormatALAC44100Stereo   uint   = 19
	featureAudioFormatAACLC44100Stereo  uint   = 20
	featureAudioFormatAACELD44100Stereo uint   = 21
	featurePTP                          uint   = 41
	featureAudioStreamConnectionSetup   uint   = 59
	featureRFC2198Redundancy            uint   = 61
	minimumPTPSourceVersionMajor               = 354
	minimumPTPSourceVersionMinor               = 54
	minimumPTPSourceVersionPatch               = 6
	screenAudioFormatPCM44100Stereo     uint64 = 0x00000800
	screenAudioFormatALAC               uint64 = 0x00040000
	screenAudioFormatAACLC44100Stereo   uint64 = 0x00400000
	screenAudioFormatAACELD44100Stereo  uint64 = 0x01000000
)

func compatibilityForReceiver(info *ReceiverInfo, encrypted, audioEnabled bool) (receiverCompatibility, error) {
	audioCodec, err := screenAudioCodec(info, aacELDEncoderAvailable || !audioEnabled)
	if err != nil && audioEnabled {
		return receiverCompatibility{}, err
	}
	if err != nil {
		// A video-only session still creates AirPlay's screen-audio descriptor so
		// legacy receivers reach the same ready state, but no audio packets follow.
		// Keep the historical descriptor value as an inert placeholder rather than
		// rejecting a usable video path for an audio mask it will never consume.
		audioCodec = AudioCodecALAC
	}
	// Apple's apsession_createKeyHolder selects media security from the
	// SupportsCoreUtilsPairingAndEncryption capability, not from control-channel
	// encryption. Legacy HKP type 3 HAP (for example an Apple TV 3 that was
	// paired over HAP) encrypts control but still requires FairPlay/AES media.
	// Without /info the capability is unknown; keep the CoreUtils assumption
	// for encrypted sessions there. Port of omarroth/doubletake 85a56d7.
	coreUtilsMedia := encrypted && (info == nil || info.supportsCoreUtilsPairing())
	policy := receiverCompatibility{
		timing:                 timingProtocolNTP,
		audioSecurity:          audioSecurityLegacyAES,
		audioConnections:       audioLayoutControlPort,
		audioCodec:             audioCodec,
		fairPlayRoots:          fairPlaySessionRoot,
		recordBeforeMediaSetup: !encrypted || coreUtilsMedia,
	}
	if coreUtilsMedia {
		// A CoreUtils key holder carries its key references in the stream
		// descriptors; legacy root ekey/eiv fields are neither needed nor part
		// of that setup form. A legacy key holder keeps them at the session root
		// even when HAP encrypts the control connection.
		policy.audioSecurity = audioSecurityChaCha
		policy.fairPlayRoots = fairPlayDescriptorOnly
	}

	if info == nil {
		return policy, nil
	}

	// Feature 59 specifies streamConnections. It does not select SETUP order;
	// the sender starts with Apple's control-first sequence and negotiates a
	// legacy media-first sequence only after an explicit protocol rejection.
	if info.HasFeature(featureAudioStreamConnectionSetup) {
		policy.audioConnections = audioLayoutStreamConnections
	}
	policy.audioRFC2198 = info.HasFeature(featureRFC2198Redundancy)

	// The sender gates PTP on both feature 41 and SourceVersion 354.54.6. PTP is
	// meaningful here only after pair-verify actually encrypted the control
	// channel. Receivers which advertise PTP but decline it during SETUP are
	// handled from that protocol response rather than by model or version rules.
	// macOS 26.6.2 accepts a PTP video session but presents only its first
	// picture, so no SETUP failure reveals it. Its NTP path presents the
	// continuing frame stream.
	if encrypted && info.HasFeature(featurePTP) && supportsPTPSourceVersion(info.SourceVersion) && !isMacReceiver(info) {
		policy.timing = timingProtocolPTP
	}

	return policy, nil
}

func screenAudioCodec(info *ReceiverInfo, allowAACELD bool) (AudioCodec, error) {
	if info == nil {
		return AudioCodecALAC, nil
	}
	mask := uint64(info.effectiveSupportedFormats().ScreenStream)
	if mask == 0 {
		return AudioCodecALAC, nil
	}
	if mask&screenAudioFormatAACELD44100Stereo != 0 && allowAACELD {
		return AudioCodecAACELD, nil
	}
	if mask&screenAudioFormatALAC != 0 {
		return AudioCodecALAC, nil
	}
	if mask&screenAudioFormatAACELD44100Stereo != 0 {
		return 0, fmt.Errorf("%w: receiver only offers AAC-ELD for screen audio", ErrAACELDUnavailable)
	}
	return 0, fmt.Errorf(
		"receiver advertises unsupported supportedFormats.screenStream mask 0x%x (need ALAC 0x%x or AAC-ELD 0x%x)",
		mask, screenAudioFormatALAC, screenAudioFormatAACELD44100Stereo,
	)
}

func supportsPTPSourceVersion(sourceVersion string) bool {
	major, minor, patch, ok := parseSourceVersion(sourceVersion)
	if !ok {
		return false
	}
	return compareVersion(
		major, minor, patch,
		minimumPTPSourceVersionMajor,
		minimumPTPSourceVersionMinor,
		minimumPTPSourceVersionPatch,
	) >= 0
}

func parseSourceVersion(sourceVersion string) (major, minor, patch int, ok bool) {
	parts := strings.Split(sourceVersion, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, 0, false
	}
	values := []*int{&major, &minor, &patch}
	for index, part := range parts {
		if part == "" {
			return 0, 0, 0, false
		}
		value, err := strconv.Atoi(part)
		if err != nil || value < 0 {
			return 0, 0, 0, false
		}
		*values[index] = value
	}
	return major, minor, patch, true
}

func compareVersion(aMajor, aMinor, aPatch, bMajor, bMinor, bPatch int) int {
	for _, pair := range [][2]int{
		{aMajor, bMajor},
		{aMinor, bMinor},
		{aPatch, bPatch},
	} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	return 0
}

func (p receiverCompatibility) sourceVersion() string {
	if p.audioSecurity == audioSecurityChaCha {
		return modernAirPlaySourceVersion
	}
	return legacyAirPlaySourceVersion
}

func (p receiverCompatibility) permitsLocalPTPClock() bool {
	return p.timing == timingProtocolPTP
}

func (p receiverCompatibility) fairPlayOnSessionRoot() bool {
	return p.fairPlayRoots == fairPlaySessionRoot
}
