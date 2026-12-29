BEGIN;
CREATE EXTENSION vector;
SELECT (SELECT default_version FROM pg_available_extensions WHERE name = 'vector'),
       (SELECT extversion FROM pg_extension WHERE extname = 'vector'),
       current_setting('archive_mode'), system_identifier
  FROM pg_control_system();
ROLLBACK;
