COPY public.orders (id, total) FROM 'orders.csv'
DELIMITER ','
CSV HEADER;
CREATE TABLE public.audit (id int);
