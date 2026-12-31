# Uploads of private files go through Elitea when encryption is on (#4520, ADR-0063)

What changed: with `ELITEA_OBJECT_ENCRYPTION=on`, a transfer grant for a private bucket never starts an upload in parts by the client and never gives a presigned address, whatever the size. Its `url` is the upload address of Elitea, and the file is encrypted on its way to the bucket. A client that started an upload in parts before the setting was switched on gets the answer `409` with the error code `multipart_not_available` for its next part and for its completion. The answer means: create a new transfer grant and send the whole file to its `url`. The client can still abort the old upload. A client that handles the answer by starting again shows no error to a person.

Who is affected: operators who switch the setting on, and the people who write clients against the transfer grant API. The web app, the mobile app and the desktop app do not upload in parts today, so they are not affected. A script that uploads big files in parts must read the grant: when the answer holds `upload_id` it uploads in parts, and when it holds `url` it sends the file to that address.

What to do: nothing. A big upload of a private file now runs through elitea-main, so its network and CPU count against the replicas, and the proxy in front of Elitea must accept the size of the largest file.
