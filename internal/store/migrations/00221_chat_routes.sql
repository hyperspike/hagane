-- +goose Up
-- CH4 part two, slice 1 (docs/design/chat.md): which reasons go to your
-- Hagane conversation, and a wake when your inbox changes.
--
-- Your Hagane conversation keeps nothing: it is your inbox's entries whose
-- reason you route to chat (chat_reasons; null is the default), read live.
-- Email's reasons stay in email_preferences.

ALTER TABLE chat_user_settings ADD COLUMN chat_reasons text[]
  CHECK (chat_reasons <@ ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'access', 'channel', 'here', 'author',
                               'participating', 'subscribed', 'watching']);

-- +goose StatementBegin
-- The reasons the request's principal routes to chat: the personal ones
-- by default.
CREATE FUNCTION hagane_chat_reasons() RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT s.chat_reasons FROM chat_user_settings s WHERE s.principal_id = hagane_current_principal()),
    ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'access'])
$$;

-- Wakes whoever follows principal NEW's inbox (the sync hub's sockets),
-- on the chat feed's channel: a principal's id is never a conversation's.
-- One notice per principal and transaction, however many rows change.
CREATE FUNCTION hagane_inbox_notify() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('hagane_chat', CASE WHEN TG_OP = 'DELETE' THEN OLD.principal_id ELSE NEW.principal_id END::text);
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER notifications_inbox_notify AFTER INSERT OR UPDATE OR DELETE ON notifications FOR EACH ROW EXECUTE FUNCTION hagane_inbox_notify();

REVOKE ALL ON FUNCTION hagane_chat_reasons() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_chat_reasons() TO hagane_app;

-- +goose Down
DROP TRIGGER notifications_inbox_notify ON notifications;
DROP FUNCTION hagane_inbox_notify();
DROP FUNCTION hagane_chat_reasons();
ALTER TABLE chat_user_settings DROP COLUMN chat_reasons;
