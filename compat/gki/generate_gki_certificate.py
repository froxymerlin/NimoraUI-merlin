"""The merlin v2 image does not use GKI v4 signatures.

Ubuntu's mkbootimg imports this helper unconditionally even for v2 images, but
the package does not install it. This stub intentionally fails if a caller ever
tries to make a GKI-signed image.
"""

def generate_gki_certificate(*args, **kwargs):
    raise RuntimeError("Nimora merlin images do not use GKI signature generation")
