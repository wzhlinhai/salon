-- +goose Up
-- 项目的颜色类别（剪、染、烫、护理）；空表示店里还没选过，由系统按类别名和项目名推断。
ALTER TABLE items ADD COLUMN color text CHECK (color IN ('cut','dye','perm','care'));

-- +goose Down
ALTER TABLE items DROP COLUMN color;
