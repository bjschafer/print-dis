-- +goose Up
-- The model in Manyfold a request is for, when it was printed before
-- (docs/design.md section 5b); both empty for none. The name is copied when
-- it is picked, so a request still reads right without Manyfold.
alter table requests
  add column manyfold_id text not null default '',
  add column manyfold_name text not null default '';

-- +goose Down
alter table requests drop column manyfold_id, drop column manyfold_name;
