CREATE TABLE public.contacts (email text);
SELECT id::int FROM public.contacts;
COPY public.contacts (email) FROM stdin;
alice@example.com
bob@corp.org
carol@mail.net
dave@team.io
\.
