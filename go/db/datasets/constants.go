package datasets

// Platform actions this package calls, and its defaults.
const (
	ActionExecuteSql      = "agent_db_execute_sql"
	ActionDescribeDataset = "agent_db_describe_dataset"
	ActionCreateDataset   = "agent_db_create_dataset"
	ActionDropDataset     = "agent_db_drop_dataset"
	// DefaultPageSize matches the platform's max_result_rows default, so a full page is the
	// most one call returns.
	DefaultPageSize = 10000
	// IdColumn is the primary key the platform injects into every dataset.
	IdColumn = "id"
)
