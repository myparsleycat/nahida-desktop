package gameplatform

const (
	// NexonPlugImage is the image name of the NexonPlug client and its browser subprocesses.
	NexonPlugImage = "NexonPlug.exe"
	// NGSXImage is the image name of the NGS-X anti-cheat process a Nexon game starts as its child.
	NGSXImage = "grap-core64.aes"
)

// NexonLaunchURI returns the request that makes Nexon Game Manager start the game with the given number.
func NexonLaunchURI(gameID string) string {
	return "ngm://launch/ -mode:pluglaunch -game:" + gameID
}
