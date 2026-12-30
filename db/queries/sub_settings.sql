-- name: GetSubSettings :one
SELECT * FROM sub_settings WHERE id = 1;

-- name: UpdateSubSettings :one
UPDATE sub_settings
SET profile_title = $1,
    announce_text = $2,
    support_url = $3,
    web_page_url = $4,
    update_interval_hours = $5,
    shuffle_enabled = $6,
    data_version = data_version + 1
WHERE id = 1
RETURNING *;

-- name: BumpSubDataVersion :one
UPDATE sub_settings
SET data_version = data_version + 1
WHERE id = 1
RETURNING data_version;
