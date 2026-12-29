-- Fail before any action in a session that does not match its own disposable cluster.
SELECT ctl.system_identifier::text = :'expected_id'
   AND current_database() = :'expected_db'
   AND current_setting('server_version_num')::int / 10000 = :'major'::int
   AND current_setting('port') = :'port' AND current_setting('data_directory') = :'data'
   AND current_setting('unix_socket_directories') = :'socket'
   AND current_setting('listen_addresses') = ''
   AND inet_client_addr() IS NULL AND inet_server_addr() IS NULL
   AND current_setting('data_checksums') = 'on' AND NOT pg_is_in_recovery()
   AND pg_encoding_to_char(d.encoding) = 'UTF8' AND d.datcollate = 'C' AND d.datctype = 'C'
   AND CASE WHEN current_database() = 'astra_icu' THEN
            to_jsonb(d)->>'datlocprovider' = 'i'
            AND coalesce(to_jsonb(d)->>'datlocale', to_jsonb(d)->>'daticulocale') = 'und'
       WHEN :'major' = '14' THEN NOT (to_jsonb(d) ? 'datlocprovider')
       ELSE to_jsonb(d)->>'datlocprovider' = 'c' END
   AND EXISTS (SELECT FROM pg_catalog.pg_config WHERE name = 'SHAREDIR'
               AND setting = '/usr/share/postgresql/' || :'major') AS correct_pair
FROM pg_catalog.pg_control_system() ctl CROSS JOIN pg_catalog.pg_database d
WHERE d.datname = current_database()
\gset
\if :correct_pair
\else
    SELECT 'wrong text-copy cluster, package or database'::integer;
\endif
