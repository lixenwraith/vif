package com.lixen.vif;

import static org.junit.Assert.assertArrayEquals;
import static org.junit.Assert.assertEquals;

import android.graphics.Color;

import androidx.test.ext.junit.runners.AndroidJUnit4;

import com.lixen.vif.game.Game;
import com.lixen.vif.game.Probe;

import java.nio.ByteBuffer;
import java.nio.ByteOrder;

import org.junit.Test;
import org.junit.runner.RunWith;

@RunWith(AndroidJUnit4.class)
public class CellDrawerTest {
    /** The Canvas drawer paints each strike's probe to the pixels Go's raster draws for it. */
    @Test
    public void theCanvasDrawerPaintsTheRastersPixels() {
        for (int height : new int[] {12, 16, 24}) {
            Probe probe = Game.newProbe(16, height);
            CellDrawer.OnCanvas drawer = new CellDrawer.OnCanvas(probe.atlas());
            assertEquals("the font has no strike of this height", height, drawer.cellHeight);
            drawer.apply(probe.frame());
            ByteBuffer got = ByteBuffer.allocate(drawer.screen.getByteCount());
            drawer.screen.copyPixelsToBuffer(got);
            assertArrayEquals("the strike " + height + " pixels tall", probe.pixels(), got.array());
        }
    }

    /**
     * The slots behind a frame are in the mask before its cells paint. Past its height they grow
     * it to the count the frame names and it keeps those it held; one used again is overwritten.
     */
    @Test
    public void theSlotsBehindAFrameJoinTheMask() {
        final int w = Color.WHITE, b = Color.BLACK, rgb = 0xffffff, made = -1;
        final byte on = (byte) 0xff;
        // A cell is 2 pixels by 1; the texture's one slot, an underline too, sets the left one
        CellDrawer.OnCanvas drawer = new CellDrawer.OnCanvas(bytes(14).putInt(2).putInt(1).putInt(1).put(on).array());

        // An underline of a color of its own, then slots 1 and 3 of the 4 there are now
        drawer.apply(bytes(96).putInt(3).putInt(1).putInt(3)
                .putInt(0).putInt(-1).putInt(0x08 << 24 | rgb).putInt(0)
                .putInt(1).putInt(1).putInt(rgb).putInt(0)
                .putInt(2).putInt(3).putInt(rgb).putInt(0)
                .putInt(0).putInt(rgb)
                .putInt(made).putInt(4)
                .putInt(1).putInt(1).put((byte) 0).put(on)
                .putInt(3).putInt(1).put(on).put(on).array());
        assertArrayEquals(new int[] {w, b, b, w, w, w}, pixels(drawer));

        drawer.apply(bytes(46).putInt(3).putInt(1).putInt(1)
                .putInt(1).putInt(1).putInt(rgb).putInt(0)
                .putInt(made).putInt(4)
                .putInt(1).putInt(1).put(on).put((byte) 0).array());
        assertArrayEquals(new int[] {w, b, w, b, w, w}, pixels(drawer));
    }

    private static ByteBuffer bytes(int n) {
        return ByteBuffer.allocate(n).order(ByteOrder.LITTLE_ENDIAN);
    }

    private static int[] pixels(CellDrawer.OnCanvas drawer) {
        int w = drawer.screen.getWidth(), h = drawer.screen.getHeight();
        int[] pixels = new int[w * h];
        drawer.screen.getPixels(pixels, 0, w, 0, 0, w, h);
        return pixels;
    }
}
