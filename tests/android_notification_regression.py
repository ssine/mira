#!/usr/bin/env python3
"""Exercise Mira's Android notification posting and cancellation with a JDK."""
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
NOTIFICATIONS = ROOT / "node/android/src/main/java/com/ssine/codexnode/CompletionNotifications.java"

# Only model the platform state observed by CompletionNotifications.
STUBS = {
    "android.Manifest": """public class Manifest {public static class permission {
        public static final String POST_NOTIFICATIONS="permission"; }}""",
    "android.os.Build": "public class Build {public static class VERSION {public static int SDK_INT=35;}}",
    "android.content.pm.PackageManager": "public class PackageManager {public static int PERMISSION_GRANTED=0;}",
    "android.content.Context": """
public class Context {
    public static int MODE_PRIVATE=0;
    public android.app.NotificationManager manager=new android.app.NotificationManager();
    private SharedPreferences prefs=new SharedPreferences();
    public SharedPreferences getSharedPreferences(String name,int mode){return prefs;}
    public <T>T getSystemService(Class<T> c){return c.cast(manager);}
    public int checkSelfPermission(String key){return 0;}
}""",
    "android.content.SharedPreferences": """
public class SharedPreferences {
    private java.util.Map<String,Object> data=new java.util.HashMap<>();
    public boolean getBoolean(String k,boolean v){return (Boolean)data.getOrDefault(k,v);}
    public String getString(String k,String v){return (String)data.getOrDefault(k,v);}
    public SharedPreferences edit(){return this;}
    public SharedPreferences putString(String k,String v){data.put(k,v);return this;}
    public SharedPreferences putBoolean(String k,boolean v){data.put(k,v);return this;}
    public boolean commit(){return true;}
}""",
    "android.content.Intent": """
public class Intent {
    public static int FLAG_ACTIVITY_CLEAR_TOP=1,FLAG_ACTIVITY_SINGLE_TOP=2,FLAG_ACTIVITY_NEW_TASK=4;
    public static String ACTION_VIEW="view",CATEGORY_BROWSABLE="browse";
    public Object action, target;
    public java.util.Map<String,String> extras=new java.util.HashMap<>();
    public Intent(Object action,Object target){this.action=action;this.target=target;}
    public Intent setAction(String a){return this;} public Intent setData(Object d){return this;}
    public Intent addCategory(String c){return this;} public Intent addFlags(int f){return this;}
    public Intent putExtra(String k,String v){extras.put(k,v);return this;}
}""",
    "android.net.Uri": """
public class Uri {
    public static Uri parse(String s){return new Uri();}
    public String getHost(){return "";} public String getScheme(){return "https";} public String getUserInfo(){return null;}
}""",
    "android.app.PendingIntent": """public class PendingIntent {
    public static int FLAG_UPDATE_CURRENT=1,FLAG_IMMUTABLE=2;
    public static android.content.Intent last;
    public static PendingIntent getActivity(Object... args){last=(android.content.Intent)args[2];return new PendingIntent();}
}""",
    "android.app.NotificationChannel": """public class NotificationChannel {
    public NotificationChannel(Object... args){} public int getImportance(){return 1;} public void setDescription(String s){}
}""",
    "android.service.notification.StatusBarNotification": """public class StatusBarNotification {
    public String getTag(){return null;} public int getId(){return 0;}
}""",
    "android.app.NotificationManager": """
public class NotificationManager {
    public static int IMPORTANCE_NONE=0,IMPORTANCE_DEFAULT=1,IMPORTANCE_HIGH=2,IMPORTANCE_LOW=3;
    public java.util.Set<String> active=new java.util.HashSet<>();
    public int posts;
    public void notify(String tag,int id,Notification n){posts++;active.add(tag+"/"+id);}
    public void cancel(String tag,int id){active.remove(tag+"/"+id);}
    public boolean areNotificationsEnabled(){return true;}
    public NotificationChannel getNotificationChannel(String key){return null;}
    public void createNotificationChannel(NotificationChannel channel){}
    public android.service.notification.StatusBarNotification[] getActiveNotifications(){throw new AssertionError();}
}""",
    "android.app.Notification": """
public class Notification {
    public static String CATEGORY_STATUS="status",CATEGORY_ERROR="error";
    public static int VISIBILITY_PRIVATE=1;
    public static class BigTextStyle {public BigTextStyle bigText(String s){return this;}}
    public static class Builder {
        public Builder(Object... args){}
        public Notification build(){return new Notification();}
""" + "".join(f"public Builder set{name}(Object value){{return this;}}\n" for name in
              "SmallIcon ContentTitle ContentText ContentIntent AutoCancel OnlyAlertOnce Visibility Category ShowWhen When Style".split()) + "}}",
    "org.json.JSONObject": """
import java.util.*;
public class JSONObject {
    private final Map<String,Object> fields=new HashMap<>();
    private static final Map<String,Map<String,Object>> saved=new HashMap<>();
    public JSONObject(){}
    public JSONObject(String key){fields.putAll(saved.getOrDefault(key,Map.of()));}
    public String toString(){String key=UUID.randomUUID().toString();saved.put(key,Map.copyOf(fields));return key;}
    public JSONObject put(String k,Object v){fields.put(k,v);return this;}
    public String optString(String k){return fields.getOrDefault(k,"").toString();}
    public long optLong(String k){return (Long)fields.getOrDefault(k,0L);}
    public boolean has(String k){return fields.containsKey(k);}
    public void remove(String k){fields.remove(k);}
    public Iterator<String> keys(){return fields.keySet().iterator();}
}""",
    "com.ssine.codexnode.Harness": """
import android.content.Context;
import org.json.JSONObject;
import java.util.*;
class R {static class drawable {static int ic_launcher=1;}}
class ConsoleActivity {}
class BuildConfig {static final boolean DEBUG=false;}
class NodeConfig {
    String serverUrl="https://mira.example",nodeKey="test";
    static NodeConfig load(Context c){return new NodeConfig();}
}
public class Harness {
    static final String thread=UUID.randomUUID().toString();
    static JSONObject message(String id) {
        return new JSONObject().put("deliveryId",id).put("serverUrl","https://mira.example");
    }
    static JSONObject post(String id) {
        return message(id).put("threadId",thread).put("title","Test").put("expiresAt",System.currentTimeMillis()+60000L);
    }
    static JSONObject dismiss(String id){return message(id).put("kind","dismiss");}
    public static void main(String[] args) throws Exception {
        Context c=new Context();
        CompletionNotifications.setEnabled(c,true);
        String first=UUID.randomUUID().toString(),second=UUID.randomUUID().toString(),late=UUID.randomUUID().toString();
        JSONObject ack=CompletionNotifications.deliver(c,post(first));
        assert ack.optString("dismissible").equals("true");
        CompletionNotifications.deliver(c,post(second));
        c.manager.active.add("alert:"+first+"/1");
        c.manager.active.add("service");
        for(JSONObject bad:List.of(dismiss("invalid"),dismiss(first).put("targetKind","service"),dismiss(first).put("serverUrl","https://other.example"))) {
            try {CompletionNotifications.deliver(c,bad); throw new AssertionError("accepted invalid dismissal");}
            catch(Exception expected){assert c.manager.active.size()==4;}
        }
        for(int i=0;i<2;i++){
            JSONObject result=CompletionNotifications.deliver(c,dismiss(first));
            assert result.optString("accepted").equals("true");
        }
        CompletionNotifications.deliver(c,post(first));
        CompletionNotifications.deliver(c,dismiss(late));
        CompletionNotifications.deliver(c,post(late));
        assert c.manager.posts==2;
        assert c.manager.active.equals(Set.of("completion:"+second+"/1","alert:"+first+"/1","service"));
        String id=UUID.randomUUID().toString(), link="https://mira.example:443/?view=inbox&decision="+id;
        JSONObject alert=post(id).put("kind","alert").put("level","warning").put("url",link);
        for(int i=0;i<2;i++) assert CompletionNotifications.deliver(c,alert).optString("dismissible").equals("true");
        android.content.Intent click=android.app.PendingIntent.last;
        assert click.target==ConsoleActivity.class && click.extras.get("consoleLink").equals(link);
        c.manager.active.add("completion:"+id+"/1");
        CompletionNotifications.deliver(c,dismiss(id).put("targetKind","alert"));
        CompletionNotifications.deliver(c,alert);
        assert c.manager.posts==3 && !c.manager.active.contains("alert:"+id+"/1");
        assert c.manager.active.containsAll(Set.of("completion:"+id+"/1","alert:"+first+"/1","service"));
        for(String other: List.of("https://mira.example:8443/path","https://mira.example.other/path")){
            CompletionNotifications.deliver(c,alert.put("deliveryId",UUID.randomUUID().toString()).put("url",other));
            assert android.app.PendingIntent.last.action.equals(android.content.Intent.ACTION_VIEW);
        }
    }
}""",
}


def main():
    with tempfile.TemporaryDirectory() as directory:
        sources = []
        for name, content in STUBS.items():
            package, _, cls = name.rpartition(".")
            path = Path(directory) / (cls + ".java")
            path.write_text(f"package {package};\n{content}\n")
            sources.append(path)
        subprocess.run(["javac", "-d", directory, *sources, NOTIFICATIONS, NOTIFICATIONS.with_name("ConsoleOrigin.java")], check=True)
        subprocess.run(["java", "-ea", "-cp", directory, "com.ssine.codexnode.Harness"], check=True)


if __name__ == "__main__":
    main()
