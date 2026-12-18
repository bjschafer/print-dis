-- +goose Up
-- The Requested column now takes new cards in due-date order
-- (docs/design.md section 3); put the cards already there in that order too.
update requests r set position = o.n
from (
  select id, row_number() over (order by needed_by nulls last, position, id) as n
  from requests where status = 'requested'
) o
where r.id = o.id;

-- +goose Down
-- The old manual order is gone; nothing to undo.
