package com.wails.app;

import com.google.zxing.BinaryBitmap;
import com.google.zxing.DecodeHintType;
import com.google.zxing.PlanarYUVLuminanceSource;
import com.google.zxing.ReaderException;
import com.google.zxing.common.HybridBinarizer;
import com.google.zxing.qrcode.QRCodeReader;

import java.nio.ByteBuffer;
import java.util.EnumMap;
import java.util.Map;

/** Reads a QR code from the brightness plane of a camera frame. Nothing of Android is used here. */
final class QrFrames {
    // More than a QR code can hold.
    private static final int MAX_TEXT = 8192;

    private final QRCodeReader reader = new QRCodeReader();
    private final Map<DecodeHintType, Object> hints = new EnumMap<>(DecodeHintType.class);
    private byte[] pixels = new byte[0];
    private byte[] turned = new byte[0];
    private boolean turn;

    QrFrames() {
        hints.put(DecodeHintType.TRY_HARDER, Boolean.TRUE);
    }

    /** The text of a QR code in the frame, whichever way up, or null. The rows of the plane are rowStride bytes apart. */
    String read(ByteBuffer plane, int rowStride, int width, int height) {
        int size = rowStride * height;
        if (width <= 0 || height <= 0 || rowStride < width) return null;
        if (pixels.length != size) pixels = new byte[size];
        // The last row may end without its padding.
        plane.get(pixels, 0, Math.min(size, plane.remaining()));
        // ZXing misses about one code in a hundred in one of its four orientations, however sharp the frame is, and reads
        // it in the others: every second frame is turned by 90 degrees.
        turn = !turn;
        try {
            PlanarYUVLuminanceSource source = turn
                    ? new PlanarYUVLuminanceSource(pixels, rowStride, height, 0, 0, width, height, false)
                    : new PlanarYUVLuminanceSource(turnedPixels(rowStride, width, height), height, width, 0, 0, height, width, false);
            String text = reader.decode(new BinaryBitmap(new HybridBinarizer(source)), hints).getText();
            return text == null || text.isEmpty() || text.length() > MAX_TEXT ? null : text;
        } catch (ReaderException | RuntimeException e) {
            // No code in this frame, or one that cannot be read.
            return null;
        } finally {
            reader.reset();
        }
    }

    private byte[] turnedPixels(int rowStride, int width, int height) {
        if (turned.length != width * height) turned = new byte[width * height];
        for (int y = 0; y < height; y++) {
            for (int x = 0; x < width; x++) turned[x * height + height - 1 - y] = pixels[y * rowStride + x];
        }
        return turned;
    }
}
