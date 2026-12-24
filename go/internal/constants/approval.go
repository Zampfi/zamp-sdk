package constants

const (
	// The platform finds this prefix on stdout to learn which approval a halted program waits for; a
	// JSON object follows it.
	ToolApprovalMarker = "__ZAMP_SDK_TOOL_APPROVAL__"
	// ToolApprovalExitCode ends a program that waits for an approval.
	ToolApprovalExitCode = 43
)
