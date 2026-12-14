package com.lixen.vif;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.pm.PackageManager;
import android.graphics.Insets;
import android.net.wifi.WifiManager;
import android.os.Bundle;
import android.util.Log;
import android.view.KeyEvent;
import android.view.ViewGroup;
import android.view.WindowInsets;
import android.widget.FrameLayout;
import android.window.OnBackInvokedDispatcher;

import com.lixen.vif.game.Game;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.Inet4Address;
import java.net.InterfaceAddress;
import java.net.NetworkInterface;
import java.net.SocketException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.Collections;

/**
 * Opens on the start screen over the game's view, whose run starts behind it and
 * waits there, away, until the tap lifts it; copies the APK's wad to the files
 * directory where the game reads it as its system root, and passes the activity's
 * lifecycle to the run. Start with the extra "raster" set to paint with Go's
 * software raster instead.
 */
public final class MainActivity extends Activity {
    static final String TAG = "vif";

    private Speaker speaker;
    private GameView view;
    private StartScreen start; // over the view until its tap, null after
    private MenuDialog menu; // the configuration menu while the run has it open
    private WifiManager.MulticastLock lock; // held while the run listens and the player is at the game
    private boolean listening, resumed;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        // The system bars are drawn over the window, which wears the start screen's page
        // (themes.xml): the screen reaches every edge, and the game's strips stay dark
        getWindow().setDecorFitsSystemWindows(false);
        try {
            speaker = new Speaker();
            speaker.pause(); // silent until the start screen's tap
        } catch (UnsupportedOperationException e) {
            Log.w(TAG, "no speakers; the game runs silent", e);
        }
        view = new GameView(this, getFilesDir().getPath(), copyWad().getPath(),
                getIntent().getBooleanExtra("raster", false), speaker);
        FrameLayout root = new FrameLayout(this);
        root.addView(view);
        root.setOnApplyWindowInsetsListener((v, insets) -> {
            Insets bars = insets.getInsets(WindowInsets.Type.systemBars() | WindowInsets.Type.displayCutout());
            v.setPadding(bars.left, bars.top, bars.right, bars.bottom);
            // The keyboard covers the view rather than shrinking it: a resize crops a
            // crop_on_resize map, and what it cropped is gone when the keyboard is. One
            // raised for the menu's fields is the menu's window's, not the game's
            view.keyboardCovers(menu != null ? 0 : Math.max(0, insets.getInsets(WindowInsets.Type.ime()).bottom - bars.bottom));
            return WindowInsets.CONSUMED;
        });
        setContentView(root);
        // The start screen fills the window as Android's splash screen did, which wore
        // its page and logo (themes.xml): the splash goes at once rather than in the
        // system's animation, and the buttons it lacked fade in, the app having loaded
        start = new StartScreen(this, this::play);
        addContentView(start, new ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));
        if (android.os.Build.VERSION.SDK_INT >= 31) {
            getSplashScreen().setOnExitAnimationListener(splash -> {
                splash.remove();
                if (start != null) {
                    start.fadeIn();
                }
            });
        }
    }

    /** The start screen is up: a run started now begins away, waiting behind it for the tap. */
    boolean waiting() {
        return start != null;
    }

    /** The start screen's tap: it leaves the game it covered, which goes on at once. */
    private void play() {
        ((ViewGroup) start.getParent()).removeView(start);
        start = null;
        view.takeKeys();
        goOn();
        // Back is the game's Escape, which leaves a mode and in Normal opens the menu,
        // whose window then takes Back; Home leaves the app and :q quits the run. On
        // the start screen Back is the system's
        if (android.os.Build.VERSION.SDK_INT >= 33) {
            getOnBackInvokedDispatcher().registerOnBackInvokedCallback(
                    OnBackInvokedDispatcher.PRIORITY_DEFAULT, this::back);
        }
    }

    /** Escape to the game. */
    void back() {
        Game.key(KeyEvent.KEYCODE_BACK, 0, 0);
    }

    @Override
    protected void onResume() {
        super.onResume();
        resumed = true;
        holdLock();
        if (start == null) {
            goOn();
        }
    }

    /** The player is at the game: the speakers play, the run goes on and the view draws it. */
    private void goOn() {
        if (speaker != null) {
            speaker.resume();
        }
        Game.resume();
        view.away(false);
    }

    @Override
    protected void onPause() {
        resumed = false;
        holdLock();
        Game.pause();
        view.away(true);
        if (speaker != null) {
            speaker.pause();
        }
        super.onPause();
    }

    @Override
    protected void onDestroy() {
        listening(false);
        if (isFinishing()) {
            Game.quit();
            if (speaker != null) {
                speaker.close();
            }
        }
        super.onDestroy();
    }

    /** The run started or stopped listening for games on the local network. */
    void listening(boolean on) {
        listening = on;
        holdLock();
    }

    /**
     * The Wi-Fi drops broadcasts, a nearby game's beacon and a looking run's probe,
     * unless a multicast lock is held, which costs battery: held only while the run
     * listens and the player is at the game.
     */
    private void holdLock() {
        boolean want = listening && resumed;
        if (lock == null) {
            WifiManager wifi = want ? (WifiManager) getApplicationContext().getSystemService(Context.WIFI_SERVICE) : null;
            if (wifi == null) {
                return;
            }
            lock = wifi.createMulticastLock(TAG);
            lock.setReferenceCounted(false);
        }
        if (want && !lock.isHeld()) {
            lock.acquire();
        } else if (!want && lock.isHeld()) {
            lock.release();
        }
    }

    /**
     * The IPv4 networks this device is on, each address/prefix-length and joined by
     * commas: those of the interfaces that are up and broadcast. The Go runtime
     * cannot list them on Android, so the run asks here each time it sends.
     */
    static String subnets() {
        StringBuilder out = new StringBuilder();
        try {
            for (NetworkInterface nif : Collections.list(NetworkInterface.getNetworkInterfaces())) {
                if (!nif.isUp() || nif.isLoopback()) {
                    continue;
                }
                for (InterfaceAddress a : nif.getInterfaceAddresses()) {
                    if (a.getAddress() instanceof Inet4Address && a.getBroadcast() != null) {
                        out.append(out.length() == 0 ? "" : ",").append(a.getAddress().getHostAddress())
                                .append('/').append(a.getNetworkPrefixLength());
                    }
                }
            }
        } catch (SocketException | RuntimeException e) {
            return ""; // none listed: the run still reaches the default network
        }
        return out.toString();
    }

    /** The run ended: by the player's :q, or by an error, said as the page says it. */
    void exited(String err) {
        menu("");
        if (err.isEmpty()) {
            finish();
            return;
        }
        Log.e(TAG, "game ended: " + err);
        stopped("vif stopped: " + err.replaceFirst("\\.$", "") + ".");
    }

    /** Says why the game ended, or never started, in a dialog the app closes behind. */
    void stopped(String why) {
        if (isFinishing() || isDestroyed()) {
            finish(); // no window left to show a dialog on
            return;
        }
        new AlertDialog.Builder(this)
                .setMessage(why)
                .setPositiveButton(android.R.string.ok, null)
                .setOnDismissListener(dialog -> finish())
                .show();
    }

    /**
     * The menu as the run has it, drawn with the platform's widgets over the game: a
     * snapshot opens it or rewrites it in place, and an empty one dismisses it with
     * whatever it has up. The run alone decides when it closes.
     */
    void menu(String json) {
        if (json.isEmpty()) {
            if (menu != null) {
                menu.dismiss();
                menu = null;
            }
            return;
        }
        if (menu == null) {
            menu = new MenuDialog(this);
            menu.show();
        }
        menu.apply(json);
    }

    /** Copies the APK's wad once per install; the stamp is the install's update time. */
    private File copyWad() {
        File dir = new File(getFilesDir(), "wad");
        File stamp = new File(getFilesDir(), "wad.stamp");
        try {
            String installed = String.valueOf(
                    getPackageManager().getPackageInfo(getPackageName(), 0).lastUpdateTime);
            if (stamp.exists() && installed.equals(
                    new String(Files.readAllBytes(stamp.toPath()), StandardCharsets.UTF_8))) {
                return dir;
            }
            delete(dir);
            copy("wad", dir);
            Files.write(stamp.toPath(), installed.getBytes(StandardCharsets.UTF_8));
        } catch (IOException | PackageManager.NameNotFoundException e) {
            Log.e(TAG, "wad not copied; the game runs on its embedded files", e);
        }
        return dir;
    }

    private void copy(String asset, File to) throws IOException {
        String[] children = getAssets().list(asset);
        if (children == null || children.length == 0) {
            try (InputStream in = getAssets().open(asset); OutputStream out = new FileOutputStream(to)) {
                byte[] buf = new byte[8192];
                for (int n; (n = in.read(buf)) > 0; ) {
                    out.write(buf, 0, n);
                }
            }
            return;
        }
        if (!to.mkdirs() && !to.isDirectory()) {
            throw new IOException("cannot create " + to);
        }
        for (String child : children) {
            copy(asset + "/" + child, new File(to, child));
        }
    }

    private static void delete(File f) {
        File[] children = f.listFiles();
        if (children != null) {
            for (File child : children) {
                delete(child);
            }
        }
        f.delete();
    }
}
