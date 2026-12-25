package com.lixen.vif;

import android.graphics.Bitmap;
import android.graphics.Canvas;
import android.graphics.Color;
import android.graphics.Paint;
import android.graphics.Rect;

import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.IntBuffer;

/**
 * Paints the game's frames as Game.frame hands them over and posts the picture to
 * the view's surface, stretched over all of it. OnCanvas paints cells from the
 * atlas texture; a GLES drawer would take the same frames. FromRaster shows Go's
 * software raster, the fallback.
 */
interface CellDrawer {
    /** Applies a frame from the run; false when it changed nothing. */
    boolean apply(byte[] frame);

    /** Draws what the drawer holds over the whole surface. */
    void draw(Canvas surface);

    /** The strip's height on a surface this tall: the last row at twice its size. */
    int stripHeight(int surfaceHeight);

    /** Draws the last row's left half, the status bar's mode and input, above a keyboard covering the bottom pixels. */
    void drawStrip(Canvas surface, int covered);

    /** Frees the drawer's pixels as another replaces it, where the collector would later; it draws nothing after. */
    void release();

    /**
     * The picture painted so far at the atlas's size, kept between frames. The GPU
     * stretches it over the surface, filtered, so the grid leaves no margin; painting
     * each cell at the screen's size would cost the CPU every enlarged pixel.
     */
    abstract class Picture implements CellDrawer {
        final int cellWidth, cellHeight;
        Bitmap screen;
        private volatile int rows; // the grid's, which the UI thread reads for the strip's height
        private final Paint pixels = new Paint();
        private final Rect onSurface = new Rect(), stripSrc = new Rect(), stripDst = new Rect();

        Picture(byte[] atlas) {
            IntBuffer a = words(atlas, 0);
            cellWidth = a.get(0);
            cellHeight = a.get(1);
            pixels.setFilterBitmap(true);
        }

        /** Sizes the picture to a grid, keeping it while the grid holds. */
        final void size(int cols, int rows) {
            int w = cols * cellWidth, h = rows * cellHeight;
            if (screen == null || screen.getWidth() != w || screen.getHeight() != h) {
                free();
                screen = Bitmap.createBitmap(Math.max(1, w), Math.max(1, h), Bitmap.Config.ARGB_8888);
                this.rows = rows;
                resized();
            }
        }

        private void free() {
            if (screen != null) {
                screen.recycle();
                screen = null;
            }
        }

        @Override
        public void release() {
            free();
        }

        void resized() {
        }

        @Override
        public final void draw(Canvas surface) {
            if (screen == null) {
                surface.drawColor(Color.BLACK);
                return;
            }
            onSurface.set(0, 0, surface.getWidth(), surface.getHeight());
            surface.drawBitmap(screen, null, onSurface, pixels);
        }

        @Override
        public final int stripHeight(int surfaceHeight) {
            int rows = this.rows;
            return rows == 0 ? 0 : 2 * surfaceHeight / rows;
        }

        // Twice the size each way, so the glyphs keep their shape: the left half fills
        // the width, and the run keeps its input to that half while the keyboard is up
        @Override
        public final void drawStrip(Canvas surface, int covered) {
            if (screen == null) {
                return;
            }
            int bottom = surface.getHeight() - covered;
            stripSrc.set(0, screen.getHeight() - cellHeight, screen.getWidth() / 2, screen.getHeight());
            stripDst.set(0, bottom - stripHeight(surface.getHeight()), surface.getWidth(), bottom);
            surface.drawBitmap(screen, stripSrc, stripDst, pixels);
        }
    }

    /**
     * Paints each changed cell: its background, then its glyph and its lines in the
     * foreground. The slots a frame made join the mask before its cells, which name them.
     */
    final class OnCanvas extends Picture {
        // A record's attributes, as terminal/glyph lays them over its two colors
        private static final int UNDERLINE = 0x08 << 24; // over the foreground
        private static final int STRIKETHROUGH = 0x04 << 24, SHAPE = 27, LEFT = 0x20 << 24, RIGHT = 0x40 << 24; // over the background
        private static final int STRUCK = 4; // a strikethrough's slot, after an underline's by its shape
        private static final int MADE = -1; // where a cell's index would be: the slots the frame made follow

        private Bitmap atlas; // the mask: lines and glyphs one above the other, alpha only
        private final Paint paint = new Paint();
        private final Rect src = new Rect(), dst = new Rect();
        private Canvas canvas;

        OnCanvas(byte[] atlas) {
            super(atlas);
            int glyphs = words(atlas, 0).get(2);
            this.atlas = Bitmap.createBitmap(cellWidth, Math.max(1, glyphs * cellHeight), Bitmap.Config.ALPHA_8);
            this.atlas.copyPixelsFromBuffer(ByteBuffer.wrap(atlas, 12, cellWidth * cellHeight * glyphs));
            paint.setAntiAlias(false);
            paint.setFilterBitmap(false);
        }

        @Override
        void resized() {
            canvas = new Canvas(screen);
        }

        @Override
        public void release() {
            super.release();
            atlas.recycle();
        }

        @Override
        public boolean apply(byte[] frame) {
            IntBuffer f = words(frame, 0);
            int cols = f.get(0), n = f.get(2), behind = 3 + 4 * n;
            size(cols, f.get(1));
            while (behind < f.limit() && f.get(behind) != MADE) {
                behind += 2; // an underline's cell and the color of its own
            }
            if (behind < f.limit()) {
                take(ByteBuffer.wrap(frame).order(ByteOrder.LITTLE_ENDIAN), 4 * behind + 4);
            }
            for (int i = 0, at = 3; i < n; i++, at += 4) {
                int cell = f.get(at), slot = f.get(at + 1), fg = f.get(at + 2), bg = f.get(at + 3);
                int x = cell % cols * cellWidth, y = cell / cols * cellHeight;
                dst.set(x, y, x + cellWidth, y + cellHeight);
                paint.setColor(Color.BLACK | bg);
                canvas.drawRect(dst, paint);
                paint.setColor(Color.BLACK | fg);
                if (slot >= 0) {
                    // Either cell of a wide rune takes its half of the slot, each column twice as wide
                    int half = cellWidth / 2;
                    glyph(slot, (bg & RIGHT) != 0 ? half : 0, (bg & LEFT) != 0 ? half : cellWidth);
                }
                if ((fg & UNDERLINE) != 0) {
                    glyph(bg >>> SHAPE & 3, 0, cellWidth);
                }
                if ((bg & STRIKETHROUGH) != 0) {
                    glyph(STRUCK, 0, cellWidth);
                }
            }
            return n > 0;
        }

        // Takes what glyph.Texture.Made gave, from byte at on: how many slots there are now, then
        // each run of those made, its first slot, how many it has and their rows, a byte a pixel
        private void take(ByteBuffer made, int at) {
            int height = made.getInt(at) * cellHeight;
            if (height > atlas.getHeight()) {
                Bitmap taller = Bitmap.createBitmap(cellWidth, height, Bitmap.Config.ALPHA_8);
                ByteBuffer held = ByteBuffer.allocate(cellWidth * height);
                atlas.copyPixelsToBuffer(held);
                taller.copyPixelsFromBuffer(held.rewind());
                atlas.recycle();
                atlas = taller;
            }
            int[] texels = new int[cellWidth * cellHeight];
            for (at += 4; at < made.limit(); ) {
                int slot = made.getInt(at), end = slot + made.getInt(at + 4);
                for (at += 8; slot < end; slot++) {
                    for (int i = 0; i < texels.length; i++) {
                        texels[i] = made.get(at++) << 24;
                    }
                    atlas.setPixels(texels, 0, cellWidth, 0, slot * cellHeight, cellWidth, cellHeight);
                }
            }
        }

        // Paints a slot's columns from left up to right over the cell
        private void glyph(int slot, int left, int right) {
            src.set(left, slot * cellHeight, right, (slot + 1) * cellHeight);
            canvas.drawBitmap(atlas, src, dst, paint);
        }
    }

    /** Shows the RGBA picture Go's raster painted. */
    final class FromRaster extends Picture {
        FromRaster(byte[] atlas) {
            super(atlas);
        }

        @Override
        public boolean apply(byte[] frame) {
            IntBuffer f = words(frame, 0);
            size(f.get(0), f.get(1));
            screen.copyPixelsFromBuffer(ByteBuffer.wrap(frame, 8, frame.length - 8));
            return true;
        }
    }

    static IntBuffer words(byte[] b, int offset) {
        return ByteBuffer.wrap(b, offset, b.length - offset).slice().order(ByteOrder.LITTLE_ENDIAN).asIntBuffer();
    }
}
