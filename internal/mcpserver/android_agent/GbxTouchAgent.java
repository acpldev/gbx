package com.acpldev.gbx;

import android.content.ClipData;
import android.content.ClipDescription;
import android.os.Build;
import android.os.IBinder;
import android.os.PersistableBundle;
import android.os.SystemClock;
import android.util.Base64;
import android.view.InputDevice;
import android.view.InputEvent;
import android.view.KeyCharacterMap;
import android.view.KeyEvent;
import android.view.MotionEvent;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.io.PrintWriter;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

/**
 * Clean-room persistent on-device Android input injector launched via:
 *   adb shell CLASSPATH=/data/local/tmp/gbx-touch-<hash>.jar app_process / com.acpldev.gbx.GbxTouchAgent
 *
 * Uses Android's InputManagerGlobal (API 34+) / InputManager (API 24-33) and
 * DisplayManagerGlobal via reflection so zero APK installation or root access is
 * required. Runs over line-delimited stdin/stdout with <5ms injection latency,
 * preserving exact MotionEvent downTime across stateful DOWN -> MOVE -> UP calls
 * and interpolating smooth ~100Hz multi-segment touch paths and two-finger pinches.
 */
public final class GbxTouchAgent {
    private static final int INJECT_MODE_ASYNC = 0;
    private static final int INJECT_MODE_WAIT_FOR_FINISH = 2;
    private static final String EXTRA_IS_SENSITIVE_KEY = "android.content.extra.IS_SENSITIVE";
    private static final int FRAME_STEP_MS = 10; // ~100Hz smooth interpolation

    private static final class PointerState {
        final int id;
        float x;
        float y;

        PointerState(int id, float x, float y) {
            this.id = id;
            this.x = x;
            this.y = y;
        }
    }

    private final Object inputManager;
    private final Method injectMethod;
    private final Method setDisplayIdMethod;
    private final LinkedHashMap<Integer, PointerState> activePointers = new LinkedHashMap<>();
    private long gestureDownTime = 0L;

    private GbxTouchAgent(Object inputManager, Method injectMethod, Method setDisplayIdMethod) {
        this.inputManager = inputManager;
        this.injectMethod = injectMethod;
        this.setDisplayIdMethod = setDisplayIdMethod;
    }

    private static GbxTouchAgent create() throws Exception {
        Object im = null;
        Method inject = null;

        // Android 14+ (API 34+): android.hardware.input.InputManagerGlobal.getInstance()
        try {
            Class<?> imgClass = Class.forName("android.hardware.input.InputManagerGlobal");
            Method getInst = imgClass.getMethod("getInstance");
            im = getInst.invoke(null);
            if (im != null) {
                inject = imgClass.getMethod("injectInputEvent", InputEvent.class, int.class);
            }
        } catch (Throwable ignored) {
            im = null;
            inject = null;
        }

        // Android 7-13 (API 24-33): android.hardware.input.InputManager.getInstance()
        if (im == null || inject == null) {
            Class<?> imClass = Class.forName("android.hardware.input.InputManager");
            Method getInst = imClass.getMethod("getInstance");
            im = getInst.invoke(null);
            if (im == null) {
                throw new IllegalStateException("InputManager.getInstance() returned null");
            }
            inject = imClass.getMethod("injectInputEvent", InputEvent.class, int.class);
        }

        Method setDisp = null;
        try {
            setDisp = MotionEvent.class.getMethod("setDisplayId", int.class);
        } catch (Throwable ignored) {
            // API < 29 does not expose MotionEvent.setDisplayId.
        }
        return new GbxTouchAgent(im, inject, setDisp);
    }

    private static int[] queryDisplayInfo() {
        try {
            Class<?> dmgClass = Class.forName("android.hardware.display.DisplayManagerGlobal");
            Object dmg = dmgClass.getMethod("getInstance").invoke(null);
            if (dmg == null) {
                return new int[]{0, 0, 0};
            }
            Object info = dmgClass.getMethod("getDisplayInfo", int.class).invoke(dmg, 0);
            if (info == null) {
                return new int[]{0, 0, 0};
            }
            Class<?> infoClass = info.getClass();
            Field wf = infoClass.getField("logicalWidth");
            Field hf = infoClass.getField("logicalHeight");
            Field rf = infoClass.getField("rotation");
            int w = wf.getInt(info);
            int h = hf.getInt(info);
            int rot = rf.getInt(info);
            return new int[]{w, h, rot};
        } catch (Throwable ignored) {
            return new int[]{0, 0, 0};
        }
    }

    private void injectEvent(InputEvent ev) throws Exception {
        injectEvent(ev, INJECT_MODE_ASYNC);
    }

    private void injectEvent(InputEvent ev, int mode) throws Exception {
        if (setDisplayIdMethod != null && ev instanceof MotionEvent) {
            try {
                setDisplayIdMethod.invoke(ev, 0);
            } catch (Throwable ignored) {
            }
        }
        try {
            Object ok = injectMethod.invoke(inputManager, ev, mode);
            if (ok instanceof Boolean && !((Boolean) ok).booleanValue()) {
                throw new IllegalStateException("injectInputEvent returned false");
            }
        } catch (java.lang.reflect.InvocationTargetException ite) {
            Throwable cause = ite.getCause();
            if (mode != INJECT_MODE_ASYNC && cause instanceof IllegalArgumentException) {
                injectEvent(ev, INJECT_MODE_ASYNC);
                return;
            }
            if (cause instanceof Exception) {
                throw (Exception) cause;
            }
            throw new RuntimeException(cause != null ? cause : ite);
        }
    }

    private void injectMotion(int action, int releasingPointerId) throws Exception {
        int count = activePointers.size();
        if (count == 0) {
            return;
        }
        MotionEvent.PointerProperties[] props = new MotionEvent.PointerProperties[count];
        MotionEvent.PointerCoords[] coords = new MotionEvent.PointerCoords[count];
        int i = 0;
        for (PointerState ps : activePointers.values()) {
            MotionEvent.PointerProperties p = new MotionEvent.PointerProperties();
            p.id = ps.id;
            p.toolType = MotionEvent.TOOL_TYPE_FINGER;
            props[i] = p;

            MotionEvent.PointerCoords c = new MotionEvent.PointerCoords();
            c.x = ps.x;
            c.y = ps.y;
            c.pressure = (ps.id == releasingPointerId || action == MotionEvent.ACTION_UP || action == MotionEvent.ACTION_CANCEL) ? 0.0f : 1.0f;
            c.size = 1.0f;
            coords[i] = c;
            i++;
        }
        long now = SystemClock.uptimeMillis();
        if (gestureDownTime == 0L) {
            gestureDownTime = now;
        }
        MotionEvent ev = MotionEvent.obtain(
                gestureDownTime,
                now,
                action,
                count,
                props,
                coords,
                0,
                0,
                1.0f,
                1.0f,
                0,
                0,
                InputDevice.SOURCE_TOUCHSCREEN,
                0
        );
        int mode = (action == MotionEvent.ACTION_UP || action == MotionEvent.ACTION_CANCEL)
                ? INJECT_MODE_WAIT_FOR_FINISH
                : INJECT_MODE_ASYNC;
        try {
            injectEvent(ev, mode);
        } finally {
            ev.recycle();
        }
    }

    private int indexOfPointer(int pointerId) {
        int idx = 0;
        for (Integer id : activePointers.keySet()) {
            if (id.intValue() == pointerId) {
                return idx;
            }
            idx++;
        }
        return -1;
    }

    private void touchDown(int pointerId, float x, float y) throws Exception {
        PointerState existing = activePointers.get(pointerId);
        if (existing != null) {
            existing.x = x;
            existing.y = y;
            injectMotion(MotionEvent.ACTION_MOVE, -1);
            return;
        }
        boolean first = activePointers.isEmpty();
        if (first) {
            gestureDownTime = SystemClock.uptimeMillis();
        }
        activePointers.put(pointerId, new PointerState(pointerId, x, y));
        if (first) {
            injectMotion(MotionEvent.ACTION_DOWN, -1);
        } else {
            int idx = indexOfPointer(pointerId);
            int action = MotionEvent.ACTION_POINTER_DOWN | (idx << MotionEvent.ACTION_POINTER_INDEX_SHIFT);
            injectMotion(action, -1);
        }
    }

    private void touchMove(int pointerId, float x, float y, int durationMs) throws Exception {
        PointerState ps = activePointers.get(pointerId);
        if (ps == null) {
            throw new IllegalStateException("pointer " + pointerId + " is not down");
        }
        if (durationMs <= 0) {
            ps.x = x;
            ps.y = y;
            injectMotion(MotionEvent.ACTION_MOVE, -1);
            return;
        }
        int clamped = Math.min(Math.max(durationMs, 1), 10000);
        float sx = ps.x;
        float sy = ps.y;
        int steps = Math.max(1, clamped / FRAME_STEP_MS);
        long start = SystemClock.uptimeMillis();
        for (int s = 1; s <= steps; s++) {
            float t = (float) s / (float) steps;
            ps.x = sx + (x - sx) * t;
            ps.y = sy + (y - sy) * t;
            injectMotion(MotionEvent.ACTION_MOVE, -1);
            if (s < steps) {
                long target = start + ((long) clamped * s) / steps;
                long sleepMs = target - SystemClock.uptimeMillis();
                if (sleepMs > 0) {
                    SystemClock.sleep(sleepMs);
                }
            }
        }
    }

    private void touchUp(int pointerId, Float optX, Float optY) throws Exception {
        PointerState ps = activePointers.get(pointerId);
        if (ps == null) {
            return;
        }
        if (optX != null && optY != null) {
            float nx = optX.floatValue();
            float ny = optY.floatValue();
            if (Math.abs(ps.x - nx) > 0.01f || Math.abs(ps.y - ny) > 0.01f) {
                ps.x = nx;
                ps.y = ny;
                injectMotion(MotionEvent.ACTION_MOVE, -1);
            }
        }
        if (activePointers.size() == 1) {
            injectMotion(MotionEvent.ACTION_UP, pointerId);
            activePointers.clear();
            gestureDownTime = 0L;
        } else {
            int idx = indexOfPointer(pointerId);
            int action = MotionEvent.ACTION_POINTER_UP | (idx << MotionEvent.ACTION_POINTER_INDEX_SHIFT);
            injectMotion(action, pointerId);
            activePointers.remove(pointerId);
        }
    }

    private void touchUpAll() throws Exception {
        List<Integer> ids = new ArrayList<>(activePointers.keySet());
        for (int i = ids.size() - 1; i >= 0; i--) {
            touchUp(ids.get(i), null, null);
        }
    }

    private void touchCancel() throws Exception {
        if (!activePointers.isEmpty()) {
            injectMotion(MotionEvent.ACTION_CANCEL, -1);
            activePointers.clear();
            gestureDownTime = 0L;
        }
    }

    private void tap(float x, float y, int holdMs) throws Exception {
        touchUpAll();
        int clampedHold = Math.min(Math.max(holdMs, 15), 5000);
        touchDown(0, x, y);
        SystemClock.sleep(clampedHold);
        touchUp(0, x, y);
    }

    private void swipe(float x1, float y1, float x2, float y2, int durationMs, int holdStartMs, int holdEndMs) throws Exception {
        touchUpAll();
        touchDown(0, x1, y1);
        if (holdStartMs > 0) {
            SystemClock.sleep(Math.min(holdStartMs, 5000));
        }
        touchMove(0, x2, y2, Math.max(durationMs, 10));
        if (holdEndMs > 0) {
            SystemClock.sleep(Math.min(holdEndMs, 5000));
            // Emit one stationary MOVE right before UP so VelocityTracker zeroes fling velocity.
            injectMotion(MotionEvent.ACTION_MOVE, -1);
        }
        touchUp(0, x2, y2);
    }

    private void touchPath(int holdStartMs, int holdEndMs, List<float[]> waypoints) throws Exception {
        if (waypoints.isEmpty()) {
            throw new IllegalArgumentException("PATH requires at least 1 waypoint");
        }
        touchUpAll();
        float[] first = waypoints.get(0);
        touchDown(0, first[0], first[1]);
        int initialHold = Math.max(0, holdStartMs) + Math.max(0, (int) first[3]);
        if (initialHold > 0) {
            SystemClock.sleep(Math.min(initialHold, 5000));
        }
        for (int i = 1; i < waypoints.size(); i++) {
            float[] wp = waypoints.get(i);
            int segDur = (int) wp[2];
            int segHold = (int) wp[3];
            touchMove(0, wp[0], wp[1], segDur);
            if (segHold > 0) {
                SystemClock.sleep(Math.min(segHold, 5000));
                injectMotion(MotionEvent.ACTION_MOVE, -1);
            }
        }
        if (holdEndMs > 0) {
            SystemClock.sleep(Math.min(holdEndMs, 5000));
            injectMotion(MotionEvent.ACTION_MOVE, -1);
        }
        float[] last = waypoints.get(waypoints.size() - 1);
        touchUp(0, last[0], last[1]);
    }

    private void pinch(float x1a, float y1a, float x1b, float y1b, float x2a, float y2a, float x2b, float y2b, int durationMs) throws Exception {
        touchUpAll();
        touchDown(0, x1a, y1a);
        touchDown(1, x2a, y2a);
        int clamped = Math.min(Math.max(durationMs, 40), 5000);
        int steps = Math.max(2, clamped / FRAME_STEP_MS);
        long start = SystemClock.uptimeMillis();
        PointerState p0 = activePointers.get(0);
        PointerState p1 = activePointers.get(1);
        for (int s = 1; s <= steps; s++) {
            float t = (float) s / (float) steps;
            p0.x = x1a + (x1b - x1a) * t;
            p0.y = y1a + (y1b - y1a) * t;
            p1.x = x2a + (x2b - x2a) * t;
            p1.y = y2a + (y2b - y2a) * t;
            injectMotion(MotionEvent.ACTION_MOVE, -1);
            if (s < steps) {
                long target = start + ((long) clamped * s) / steps;
                long sleepMs = target - SystemClock.uptimeMillis();
                if (sleepMs > 0) {
                    SystemClock.sleep(sleepMs);
                }
            }
        }
        touchUp(1, x2b, y2b);
        touchUp(0, x1b, y1b);
    }

    private void sendKey(int keyCode) throws Exception {
        sendKeyCombo(0, keyCode);
    }

    private void sendKeyCombo(int metaState, int keyCode) throws Exception {
        boolean withCtrl = (metaState & (KeyEvent.META_CTRL_ON | KeyEvent.META_CTRL_LEFT_ON)) != 0;
        boolean withShift = (metaState & (KeyEvent.META_SHIFT_ON | KeyEvent.META_SHIFT_LEFT_ON)) != 0;
        boolean withAlt = (metaState & (KeyEvent.META_ALT_ON | KeyEvent.META_ALT_LEFT_ON)) != 0;
        long base = SystemClock.uptimeMillis();
        int activeMeta = 0;
        if (withCtrl) {
            activeMeta |= KeyEvent.META_CTRL_ON | KeyEvent.META_CTRL_LEFT_ON;
            injectEvent(new KeyEvent(base, SystemClock.uptimeMillis(), KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_CTRL_LEFT, 0,
                    activeMeta, KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD), INJECT_MODE_WAIT_FOR_FINISH);
        }
        if (withShift) {
            activeMeta |= KeyEvent.META_SHIFT_ON | KeyEvent.META_SHIFT_LEFT_ON;
            injectEvent(new KeyEvent(base, SystemClock.uptimeMillis(), KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_SHIFT_LEFT, 0,
                    activeMeta, KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD), INJECT_MODE_WAIT_FOR_FINISH);
        }
        if (withAlt) {
            activeMeta |= KeyEvent.META_ALT_ON | KeyEvent.META_ALT_LEFT_ON;
            injectEvent(new KeyEvent(base, SystemClock.uptimeMillis(), KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_ALT_LEFT, 0,
                    activeMeta, KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD), INJECT_MODE_WAIT_FOR_FINISH);
        }
        int effMeta = metaState | activeMeta;
        long now = SystemClock.uptimeMillis();
        KeyEvent down = new KeyEvent(base, now, KeyEvent.ACTION_DOWN, keyCode, 0, effMeta,
                KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD);
        injectEvent(down, INJECT_MODE_WAIT_FOR_FINISH);
        SystemClock.sleep(15);
        KeyEvent up = new KeyEvent(base, SystemClock.uptimeMillis(), KeyEvent.ACTION_UP, keyCode, 0, effMeta,
                KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD);
        injectEvent(up, INJECT_MODE_WAIT_FOR_FINISH);
        if (withAlt) {
            activeMeta &= ~(KeyEvent.META_ALT_ON | KeyEvent.META_ALT_LEFT_ON);
            injectEvent(new KeyEvent(base, SystemClock.uptimeMillis(), KeyEvent.ACTION_UP, KeyEvent.KEYCODE_ALT_LEFT, 0,
                    activeMeta, KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD), INJECT_MODE_WAIT_FOR_FINISH);
        }
        if (withShift) {
            activeMeta &= ~(KeyEvent.META_SHIFT_ON | KeyEvent.META_SHIFT_LEFT_ON);
            injectEvent(new KeyEvent(base, SystemClock.uptimeMillis(), KeyEvent.ACTION_UP, KeyEvent.KEYCODE_SHIFT_LEFT, 0,
                    activeMeta, KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD), INJECT_MODE_WAIT_FOR_FINISH);
        }
        if (withCtrl) {
            activeMeta &= ~(KeyEvent.META_CTRL_ON | KeyEvent.META_CTRL_LEFT_ON);
            injectEvent(new KeyEvent(base, SystemClock.uptimeMillis(), KeyEvent.ACTION_UP, KeyEvent.KEYCODE_CTRL_LEFT, 0,
                    activeMeta, KeyCharacterMap.VIRTUAL_KEYBOARD, 0, 0, InputDevice.SOURCE_KEYBOARD), INJECT_MODE_WAIT_FOR_FINISH);
        }
    }

    private void typeTextB64(String b64) throws Exception {
        byte[] raw = Base64.decode(b64, Base64.DEFAULT);
        String text = new String(raw, "UTF-8");
        KeyCharacterMap kcm = KeyCharacterMap.load(KeyCharacterMap.VIRTUAL_KEYBOARD);
        KeyEvent[] events = kcm.getEvents(text.toCharArray());
        if (events == null) {
            throw new IllegalArgumentException("KeyCharacterMap cannot map non-ASCII text; use PASTE_B64");
        }
        for (KeyEvent ev : events) {
            long now = SystemClock.uptimeMillis();
            KeyEvent stamped = new KeyEvent(now, now, ev.getAction(), ev.getKeyCode(),
                    ev.getRepeatCount(), ev.getMetaState(), ev.getDeviceId(), ev.getScanCode(),
                    ev.getFlags(), InputDevice.SOURCE_KEYBOARD);
            injectEvent(stamped, INJECT_MODE_WAIT_FOR_FINISH);
            SystemClock.sleep(4);
        }
    }

    /**
     * Marks the clip as sensitive (ClipDescription.EXTRA_IS_SENSITIVE, API 33+) so
     * Android 13+ suppresses the clipboard preview overlay / "Copied" toast. The key
     * is a string literal so the agent compiles against any android.jar and stays a
     * no-op on API 24-32.
     */
    private static void markClipSensitive(ClipData clip) {
        if (Build.VERSION.SDK_INT < 33) {
            return;
        }
        try {
            ClipDescription desc = clip.getDescription();
            if (desc != null) {
                PersistableBundle extras = new PersistableBundle();
                extras.putBoolean(EXTRA_IS_SENSITIVE_KEY, true);
                desc.setExtras(extras);
            }
        } catch (Throwable ignored) {
            // Best effort: a failure here must never block the paste itself.
        }
    }

    private static void setSystemClipboard(String text) throws Exception {
        Class<?> smClass = Class.forName("android.os.ServiceManager");
        Method getService = smClass.getMethod("getService", String.class);
        IBinder binder = (IBinder) getService.invoke(null, "clipboard");
        if (binder == null) {
            throw new IllegalStateException("clipboard binder unavailable");
        }
        Class<?> stubClass = Class.forName("android.content.IClipboard$Stub");
        Object clipboard = stubClass.getMethod("asInterface", IBinder.class).invoke(null, binder);
        if (clipboard == null) {
            throw new IllegalStateException("IClipboard interface unavailable");
        }
        ClipData clip = ClipData.newPlainText("gbx", text);
        markClipSensitive(clip);
        Method target = null;
        for (Method m : clipboard.getClass().getMethods()) {
            if (!"setPrimaryClip".equals(m.getName())) {
                continue;
            }
            Class<?>[] pt = m.getParameterTypes();
            if (pt.length >= 2 && pt[0] == ClipData.class && pt[1] == String.class) {
                target = m;
                break;
            }
        }
        if (target == null) {
            throw new IllegalStateException("IClipboard.setPrimaryClip method not found");
        }
        Class<?>[] pt = target.getParameterTypes();
        Object[] args = new Object[pt.length];
        args[0] = clip;
        args[1] = "com.android.shell";
        for (int i = 2; i < pt.length; i++) {
            if (pt[i] == int.class || pt[i] == Integer.class) {
                args[i] = Integer.valueOf(0);
            } else if (pt[i] == boolean.class || pt[i] == Boolean.class) {
                args[i] = Boolean.FALSE;
            } else {
                args[i] = null;
            }
        }
        try {
            target.invoke(clipboard, args);
        } catch (java.lang.reflect.InvocationTargetException ite) {
            Throwable cause = ite.getCause();
            if (cause instanceof Exception) {
                throw (Exception) cause;
            }
            throw new RuntimeException(cause != null ? cause : ite);
        }
    }

    private void pasteTextB64(String b64) throws Exception {
        byte[] raw = Base64.decode(b64, Base64.DEFAULT);
        String text = new String(raw, "UTF-8");
        setSystemClipboard(text);
        SystemClock.sleep(30);
        // KEYCODE_PASTE = 279 works across Android 7-16 without touching modifier keys.
        sendKey(279);
        SystemClock.sleep(40);
    }

    private String handleLine(String line) throws Exception {
        String trimmed = line.trim();
        if (trimmed.isEmpty()) {
            return "OK";
        }
        String[] parts = trimmed.split("\\s+");
        String cmd = parts[0].toUpperCase(Locale.US);
        switch (cmd) {
            case "PING":
                return "OK PONG";
            case "DISPLAY": {
                int[] d = queryDisplayInfo();
                return "OK " + d[0] + " " + d[1] + " " + d[2];
            }
            case "DOWN": {
                int pid = Integer.parseInt(parts[1]);
                float x = Float.parseFloat(parts[2]);
                float y = Float.parseFloat(parts[3]);
                touchDown(pid, x, y);
                return String.format(Locale.US, "OK %.1f %.1f", x, y);
            }
            case "MOVE": {
                int pid = Integer.parseInt(parts[1]);
                float x = Float.parseFloat(parts[2]);
                float y = Float.parseFloat(parts[3]);
                int dur = parts.length >= 5 ? Integer.parseInt(parts[4]) : 0;
                touchMove(pid, x, y, dur);
                return String.format(Locale.US, "OK %.1f %.1f", x, y);
            }
            case "UP": {
                int pid = Integer.parseInt(parts[1]);
                Float x = parts.length >= 4 ? Float.valueOf(Float.parseFloat(parts[2])) : null;
                Float y = parts.length >= 4 ? Float.valueOf(Float.parseFloat(parts[3])) : null;
                touchUp(pid, x, y);
                return "OK";
            }
            case "UP_ALL":
                touchUpAll();
                return "OK";
            case "CANCEL":
                touchCancel();
                return "OK";
            case "TAP": {
                float x = Float.parseFloat(parts[1]);
                float y = Float.parseFloat(parts[2]);
                int hold = parts.length >= 4 ? Integer.parseInt(parts[3]) : 25;
                tap(x, y, hold);
                return "OK";
            }
            case "DOUBLE_TAP": {
                float x = Float.parseFloat(parts[1]);
                float y = Float.parseFloat(parts[2]);
                tap(x, y, 25);
                SystemClock.sleep(80);
                tap(x, y, 25);
                return "OK";
            }
            case "SWIPE": {
                float x1 = Float.parseFloat(parts[1]);
                float y1 = Float.parseFloat(parts[2]);
                float x2 = Float.parseFloat(parts[3]);
                float y2 = Float.parseFloat(parts[4]);
                int dur = Integer.parseInt(parts[5]);
                int holdStart = parts.length >= 7 ? Integer.parseInt(parts[6]) : 0;
                int holdEnd = parts.length >= 8 ? Integer.parseInt(parts[7]) : 0;
                swipe(x1, y1, x2, y2, dur, holdStart, holdEnd);
                return "OK";
            }
            case "PATH": {
                int holdStart = Integer.parseInt(parts[1]);
                int holdEnd = Integer.parseInt(parts[2]);
                List<float[]> wps = new ArrayList<>();
                for (int i = 3; i < parts.length; i++) {
                    String[] seg = parts[i].split(",");
                    if (seg.length < 2) {
                        throw new IllegalArgumentException("invalid waypoint: " + parts[i]);
                    }
                    float wx = Float.parseFloat(seg[0]);
                    float wy = Float.parseFloat(seg[1]);
                    float wdur = seg.length >= 3 ? Float.parseFloat(seg[2]) : 0f;
                    float whold = seg.length >= 4 ? Float.parseFloat(seg[3]) : 0f;
                    wps.add(new float[]{wx, wy, wdur, whold});
                }
                touchPath(holdStart, holdEnd, wps);
                return "OK " + wps.size();
            }
            case "PINCH": {
                float x1a = Float.parseFloat(parts[1]);
                float y1a = Float.parseFloat(parts[2]);
                float x1b = Float.parseFloat(parts[3]);
                float y1b = Float.parseFloat(parts[4]);
                float x2a = Float.parseFloat(parts[5]);
                float y2a = Float.parseFloat(parts[6]);
                float x2b = Float.parseFloat(parts[7]);
                float y2b = Float.parseFloat(parts[8]);
                int dur = Integer.parseInt(parts[9]);
                pinch(x1a, y1a, x1b, y1b, x2a, y2a, x2b, y2b, dur);
                return "OK";
            }
            case "KEY": {
                int code = Integer.parseInt(parts[1]);
                sendKey(code);
                return "OK";
            }
            case "KEY_COMBO": {
                int meta = Integer.parseInt(parts[1]);
                int code = Integer.parseInt(parts[2]);
                sendKeyCombo(meta, code);
                return "OK";
            }
            case "TYPE_B64": {
                if (parts.length < 2) {
                    throw new IllegalArgumentException("TYPE_B64 requires base64 payload");
                }
                typeTextB64(parts[1]);
                return "OK";
            }
            case "PASTE_B64": {
                if (parts.length < 2) {
                    throw new IllegalArgumentException("PASTE_B64 requires base64 payload");
                }
                pasteTextB64(parts[1]);
                return "OK";
            }
            case "QUIT":
                touchCancel();
                return null;
            default:
                throw new IllegalArgumentException("unknown command: " + cmd);
        }
    }

    public static void main(String[] args) {
        PrintWriter out = new PrintWriter(System.out, true);
        GbxTouchAgent agent;
        try {
            agent = create();
        } catch (Throwable t) {
            out.println("ERR init: " + formatError(t));
            System.exit(1);
            return;
        }

        int[] disp = queryDisplayInfo();
        out.println("READY " + disp[0] + " " + disp[1] + " " + disp[2]);

        try (BufferedReader br = new BufferedReader(new InputStreamReader(System.in, "UTF-8"))) {
            String line;
            while ((line = br.readLine()) != null) {
                try {
                    String resp = agent.handleLine(line);
                    if (resp == null) {
                        out.println("OK BYE");
                        break;
                    }
                    out.println(resp);
                } catch (Throwable t) {
                    out.println("ERR " + formatError(t));
                }
            }
        } catch (Throwable ignored) {
        } finally {
            try {
                agent.touchCancel();
            } catch (Throwable ignored) {
            }
        }
    }

    private static String formatError(Throwable t) {
        String name = t.getClass().getSimpleName();
        String msg = t.getMessage();
        if (msg == null || msg.isEmpty()) {
            return name;
        }
        return (name + ": " + msg).replace('\n', ' ').replace('\r', ' ');
    }
}
