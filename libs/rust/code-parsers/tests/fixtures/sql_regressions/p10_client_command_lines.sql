\connect mydb
\i schema.sql
\echo Don't abort here
\set ON_ERROR_STOP on
CREATE TABLE public.after_psql (id int);
