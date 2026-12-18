ObjC.import('AVFoundation');
ObjC.bindFunction('getppid', ['int', []]);

// run records into the first file until the second appears or the program that started it is gone.
// Whatever it returns is an error, which osascript prints.
function run(argv) {
	const status = Number($.AVCaptureDevice.authorizationStatusForMediaType('soun'));
	if (status === 1 || status === 2) return 'denied';
	const settings = $({
		AVFormatIDKey: 1819304813, // lpcm
		AVSampleRateKey: 16000,
		AVNumberOfChannelsKey: 1,
		AVLinearPCMBitDepthKey: 16,
		AVLinearPCMIsFloatKey: false,
		AVLinearPCMIsBigEndianKey: false,
	});
	const recorder = $.AVAudioRecorder.alloc.initWithURLSettingsError($.NSURL.fileURLWithPath(argv[0]), settings, null);
	if (recorder.isNil() || !recorder.record) return 'no microphone could be opened';
	const parent = $.getppid();
	while ($.getppid() === parent && !$.NSFileManager.defaultManager.fileExistsAtPath(argv[1])) {
		$.NSRunLoop.currentRunLoop.runUntilDate($.NSDate.dateWithTimeIntervalSinceNow(0.05));
	}
	recorder.stop;
	return '';
}
