package logging

// ContentBlockType is the kind of a content block.
type ContentBlockType string

const (
	ContentBlockTypeText       ContentBlockType = "text"
	ContentBlockTypeToolUse    ContentBlockType = "tool_use"
	ContentBlockTypeToolResult ContentBlockType = "tool_result"
)

// ContentBlock is one piece of agent output: a *TextContentBlock, a *ToolUseContentBlock or a
// *ToolResultContentBlock. In a block, a nil pointer is Python's None and is sent as null.
type ContentBlock interface {
	// setDefaults fills in what the caller left out, as Python's models do when they are built.
	setDefaults(parentBlockID string)
}

// ContentBlockBase is the fields every block has.
type ContentBlockBase struct {
	Index          int     `json:"index"`       // the platform assigns it: leave it 0
	IsComplete     *bool   `json:"is_complete"` // EmitLog makes nil true, Python's default
	StartTimestamp *string `json:"start_timestamp"`
	StopTimestamp  *string `json:"stop_timestamp"`
	ParentBlockId  *string `json:"parent_block_id"` // EmitLog makes nil the running tool's id
}

func (b *ContentBlockBase) setBaseDefaults(parentBlockID string) {
	if b.IsComplete == nil {
		complete := true
		b.IsComplete = &complete
	}
	if b.ParentBlockId == nil && parentBlockID != "" {
		b.ParentBlockId = &parentBlockID
	}
}

// TextContentBlock is a text update.
type TextContentBlock struct {
	ContentBlockBase
	Type    ContentBlockType `json:"type"` // EmitLog sets it
	Content *string          `json:"content"`
}

// ToolUseContentBlock is the first half of a tool call; a ToolResultContentBlock with the same Id
// is the second.
type ToolUseContentBlock struct {
	ContentBlockBase
	Type         ContentBlockType `json:"type"` // EmitLog sets it
	Id           *string          `json:"id"`
	Name         *string          `json:"name"`
	DisplayName  *string          `json:"display_name"`
	DisplayTitle *string          `json:"display_title"` // the block's header, shown rather than Name
	InputJson    *string          `json:"input_json"`    // the tool's input as JSON text
	ToolCall     any              `json:"tool_call"`     // deprecated by the platform
}

// ToolResultContentBlock is the second half of a tool call.
type ToolResultContentBlock struct {
	ContentBlockBase
	Type    ContentBlockType `json:"type"` // EmitLog sets it
	Id      *string          `json:"id"`
	Name    *string          `json:"name"`
	Content *string          `json:"content"`
}

func (b *TextContentBlock) setDefaults(parentBlockID string) {
	b.setBaseDefaults(parentBlockID)
	b.Type = ContentBlockTypeText
}

func (b *ToolUseContentBlock) setDefaults(parentBlockID string) {
	b.setBaseDefaults(parentBlockID)
	b.Type = ContentBlockTypeToolUse
}

func (b *ToolResultContentBlock) setDefaults(parentBlockID string) {
	b.setBaseDefaults(parentBlockID)
	b.Type = ContentBlockTypeToolResult
}
