# Transparent images are put on white before a model gets them

What changed: the worker puts a PNG, WebP or GIF image with transparent pixels on a white background before it sends the image to a model. This covers chat attachments, images that a file read returns, and images that the document tools and the index ask a model about. The desktop app does the same for local threads. An opaque image is sent byte for byte. The stored file does not change. The limits do not change: 256 KiB for an image, 40 million pixels, 256 MiB for one decode, and two decodes at a time in one worker process. An image that is over a limit or cannot be decoded is sent as before.

Who is affected: everyone who gives a model images with a transparent background. An animated GIF or WebP with transparent pixels is sent as its first frame.

What to do: upgrade the worker. elitea-main does not change for this. A worker of an earlier release continues to send these images as they are.
