package phone

// Protocol limits are fixed; firm preferences are manifest settings.
var (
	zero                 = int(0)
	one                  = zero + 1
	two                  = one + one
	ten                  = (two + two + one) * two
	pageSize             = ten * ten
	webhookSkewSeconds   = (two + one) * pageSize
	maxEventBytes        = (two * two) << (ten + ten - two)
	secondsPerHour       = (ten - two - two) * ten * (ten - two - two) * ten
	httpClientErrorFloor = (two + two) * pageSize
	maxCallAddressLength = two << ten
)

const (
	automaticMatchNote      = "Couldn't match this automatically."
	contractPhone           = "phone.provider.v1"
	contractMeetings        = "meetings.provider.v1"
	triageAuto              = "auto"
	triagePending           = "pending"
	triageManual            = "manual"
	triageDismissed         = "dismissed"
	triageOrphan            = "orphan"
	outcomeProcessed        = "processed"
	outcomeUnmatched        = "unmatched"
	outcomePending          = "pending_disposition"
	outcomeFailed           = "failed"
	artifactPending         = "pending"
	artifactFiling          = "filing"
	artifactFiled           = "filed"
	kindRecording           = "recording"
	kindTranscript          = "transcript"
	kindVoicemail           = "voicemail"
	kindVoicemailTranscript = "voicemail_transcript"
	kindSummary             = "summary"
	actionCallCompleted     = "call.completed"
	actionRecordingReady    = "recording.ready"
	actionVoicemailReady    = "voicemail.ready"
	eventAssociated         = "call_associated"
	eventReassociated       = "call_reassociated"
	eventDismissed          = "call_dismissed"
	eventMeetingAssociated  = "meeting_associated"
	matterOpen              = "open"
	matterOnHold            = "on_hold"
	roleAdmin               = "admin"
	roleAttorney            = "attorney"
	roleStaff               = "staff"
	accessStaff             = "staff_and_attorney"
	accessAttorney          = "attorney_only"
	classSpam               = "spam"
	classSolicitation       = "solicitation"
	classVendor             = "vendor"
	classReferral           = "referral_source"
	classOpposing           = "opposing_counsel_general"
	classCourt              = "court_clerk"
	classExpert             = "expert"
	classClient             = "client_matter"
	classPersonal           = "personal"
	classOther              = "other"
)

var numberClasses = []string{classSpam, classSolicitation, classVendor, classReferral, classOpposing, classCourt, classExpert, classClient, classPersonal, classOther}

var (
	uuidFirst  = two * two
	uuidSecond = uuidFirst + two
	uuidThird  = uuidFirst * two
	uuidFourth = ten
	uuidEnd    = uuidThird * two
)

const (
	actionMeetingStarted     = "meeting.started"
	actionMeetingEnded       = "meeting.ended"
	actionMeetingParticipant = "meeting.participant"
	actionMeetingRecording   = "meeting.recording.ready"
	directionInbound         = "inbound"
	directionOutbound        = "outbound"
	directionInternal        = "internal"
	resultConnected          = "connected"
	resultOther              = "other"
	resultVoicemail          = "voicemail"
)

var (
	uuidVersionMask = byte(uuidEnd - one)
	uuidVersion     = byte((two + two + one) * uuidEnd)
	uuidVariantMask = byte(uuidEnd*(two+two) - one)
	uuidVariant     = byte(uuidEnd * uuidThird)
)
