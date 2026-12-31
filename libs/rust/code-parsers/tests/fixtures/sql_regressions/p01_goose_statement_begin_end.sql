-- +goose Up
-- +goose StatementBegin
CREATE TABLE orders (
    id int PRIMARY KEY
);
-- +goose StatementEnd
-- +goose Down
DROP TABLE orders;
