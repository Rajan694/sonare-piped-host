package vip.sonare.host;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/** Receives the result of a command Termux ran for us (RUN_COMMAND_PENDING_INTENT). */
public class CommandResultReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        Termux.deliver(intent.getIntExtra("id", -1), intent.getBundleExtra("result"));
    }
}
